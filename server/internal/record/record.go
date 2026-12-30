// Package record manages hub-side recordings and the recordings folder
// (which also receives recordings and snapshots uploaded by phones).
package record

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/ifeelsam/sightline/server/internal/h26x"
	"github.com/ifeelsam/sightline/server/internal/hub"
	"github.com/ifeelsam/sightline/server/internal/mp4"
	"github.com/ifeelsam/sightline/server/internal/wire"
)

type Manager struct {
	Dir      string
	MaxBytes int64 // 0 = unlimited; oldest files are deleted beyond this
	log      *slog.Logger
	mu       sync.Mutex
	active   map[string]*session
}

type session struct {
	stop    chan struct{}
	once    sync.Once // closes stop: two people may press Stop together
	done    chan struct{}
	started time.Time
	file    string
	bytes   func() int64
}

func NewManager(dir string, maxBytes int64, log *slog.Logger) *Manager {
	os.MkdirAll(dir, 0o755)
	m := &Manager{Dir: dir, MaxBytes: maxBytes, log: log, active: map[string]*session{}}
	m.recover()
	return m
}

// recover finishes recordings interrupted by a crash: the fragmented
// .part.mp4 is playable, so it is simply renamed. An empty one (it died within
// the first second) has nothing to keep.
func (m *Manager) recover() {
	filepath.Walk(m.Dir, func(p string, info os.FileInfo, err error) error {
		if err == nil && strings.HasSuffix(p, ".mp4.part.mp4") {
			if info.Size() == 0 {
				os.Remove(p)
				return nil
			}
			final := strings.TrimSuffix(p, ".mp4.part.mp4") + "_recovered.mp4"
			os.Rename(p, final)
			m.log.Info("recovered interrupted recording", "file", final)
		}
		return nil
	})
}

// Status of a camera's hub recording.
type Status struct {
	Recording bool      `json:"recording"`
	Since     time.Time `json:"since,omitempty"`
	File      string    `json:"file,omitempty"`
	Bytes     int64     `json:"bytes"`
}

func (m *Manager) Status(cam string) Status {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.active[cam]
	if s == nil {
		return Status{}
	}
	st := Status{Recording: true, Since: s.started, Bytes: s.bytes()}
	if s.file != "" { // still waiting for the first keyframe
		st.File = filepath.Base(s.file)
	}
	return st
}

// Start records a camera until Stop. Changing codec settings mid-recording
// closes the file and continues in a new one.
func (m *Manager) Start(c *hub.Camera) error {
	m.mu.Lock()
	if m.active[c.ID] != nil {
		m.mu.Unlock()
		return errors.New("already recording")
	}
	s := &session{stop: make(chan struct{}), done: make(chan struct{}), started: time.Now(), bytes: func() int64 { return 0 }}
	m.active[c.ID] = s
	m.mu.Unlock()
	sub := c.Subscribe(4096, false)
	go func() {
		defer close(s.done)
		defer sub.Close()
		defer func() {
			m.mu.Lock()
			delete(m.active, c.ID)
			m.mu.Unlock()
		}()
		m.run(c, sub, s)
	}()
	m.log.Info("recording started", "camera", c.ID)
	return nil
}

func (m *Manager) Stop(cam string) error {
	m.mu.Lock()
	s := m.active[cam]
	m.mu.Unlock()
	if s == nil {
		return errors.New("not recording")
	}
	s.once.Do(func() { close(s.stop) })
	<-s.done
	return nil
}

func (m *Manager) run(c *hub.Camera, sub *hub.Sub, s *session) {
	var rec *mp4.Recorder
	gen, hasAudio := -1, false
	part := 0
	finish := func() {
		if rec == nil {
			return
		}
		path, err := rec.Finish()
		if err != nil {
			m.log.Warn("recording finalize failed; fragmented file kept", "file", path, "err", err)
		} else if path != "" {
			m.log.Info("recording saved", "file", path)
		}
		rec = nil
		m.enforceQuota()
	}
	defer finish()
	for {
		select {
		case <-s.stop:
			return
		case f := <-sub.C:
			if f.Event != nil || f.Config {
				continue
			}
			info := c.Info()
			// f.Gen, not info.Gen: frames from before a codec change may still be
			// queued, and belong in the old file.
			if rec == nil || f.Gen != gen {
				if f.Track != wire.TrackVideo || !f.Key || f.Gen != info.Gen {
					continue
				}
				finish()
				tracks, err := Tracks(info)
				if err != nil {
					m.log.Warn("cannot record yet", "camera", c.ID, "err", err)
					continue
				}
				part++
				name := s.started.Format("2006-01-02_15-04-05") + "_hub"
				if part > 1 {
					name += fmt.Sprintf("_part%d", part)
				}
				dir := filepath.Join(m.Dir, c.ID)
				os.MkdirAll(dir, 0o755)
				path := filepath.Join(dir, name+".mp4")
				rec, err = mp4.NewRecorder(path, tracks)
				if err != nil {
					m.log.Warn("cannot create recording", "err", err)
					return
				}
				gen, hasAudio = f.Gen, len(tracks) > 1
				r := rec
				m.mu.Lock()
				s.file, s.bytes = path, r.Bytes
				m.mu.Unlock()
			}
			track := 0
			if f.Track == wire.TrackAudio {
				if !hasAudio {
					continue
				}
				track = 1
			}
			if err := rec.Write(track, f.Data, f.PTS, f.Key); err != nil {
				m.log.Warn("recording write failed", "err", err)
				return
			}
		}
	}
}

// Tracks describes a camera's streams for an MP4 file.
func Tracks(info hub.Info) ([]mp4.Track, error) {
	if info.Video == nil || info.VideoConfig == nil {
		return nil, errors.New("no video yet")
	}
	var ps h26x.ParamSets
	ps.Extract(info.Video.Codec, h26x.SplitAnnexB(info.VideoConfig))
	if !ps.Complete(info.Video.Codec) {
		return nil, errors.New("incomplete codec parameters")
	}
	tracks := []mp4.Track{{Video: true, Codec: info.Video.Codec, Width: info.Video.Width, Height: info.Video.Height, Params: ps}}
	if info.Audio != nil && len(info.AudioConfig) >= 2 {
		tracks = append(tracks, mp4.Track{Codec: "aac", ASC: info.AudioConfig, SampleRate: info.Audio.SampleRate, Channels: info.Audio.Channels})
	}
	return tracks, nil
}

// File is one entry of the recordings folder.
type File struct {
	Camera  string    `json:"camera"`
	Name    string    `json:"name"`
	Path    string    `json:"path"` // relative, for download URLs
	Kind    string    `json:"kind"` // recording or snapshot
	Source  string    `json:"source"`
	Size    int64     `json:"size"`
	ModTime time.Time `json:"time"`
}

// List returns finished files, newest first.
func (m *Manager) List() []File {
	out := []File{} // never nil: the API must send [], not null
	filepath.Walk(m.Dir, func(p string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() || strings.HasSuffix(p, ".part") || strings.Contains(p, ".part.") || strings.HasSuffix(p, ".tmp") {
			return nil
		}
		rel, _ := filepath.Rel(m.Dir, p)
		parts := strings.Split(filepath.ToSlash(rel), "/")
		if len(parts) < 2 {
			return nil
		}
		f := File{Camera: parts[0], Name: info.Name(), Path: filepath.ToSlash(rel), Size: info.Size(), ModTime: info.ModTime(), Kind: "recording", Source: "phone"}
		if strings.Contains(rel, "snapshots") || strings.HasSuffix(p, ".jpg") || strings.HasSuffix(p, ".png") {
			f.Kind = "snapshot"
		}
		if strings.Contains(info.Name(), "_hub") {
			f.Source = "hub"
		}
		out = append(out, f)
		return nil
	})
	sort.Slice(out, func(i, j int) bool { return out[i].ModTime.After(out[j].ModTime) })
	return out
}

// Resolve maps a relative path from the API to a file inside Dir.
func (m *Manager) Resolve(rel string) (string, error) {
	clean := filepath.Clean("/" + rel)
	p := filepath.Join(m.Dir, clean)
	if !strings.HasPrefix(p, filepath.Clean(m.Dir)+string(os.PathSeparator)) {
		return "", errors.New("bad path")
	}
	return p, nil
}

func (m *Manager) Delete(rel string) error {
	p, err := m.Resolve(rel)
	if err != nil {
		return err
	}
	return os.Remove(p)
}

// SaveSnapshot stores an image uploaded by a browser.
func (m *Manager) SaveSnapshot(cam string, data []byte, ext string) (string, error) {
	dir := filepath.Join(m.Dir, cam, "snapshots")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	p := filepath.Join(dir, time.Now().Format("2006-01-02_15-04-05.000")+"_hub"+ext)
	return p, os.WriteFile(p, data, 0o644)
}

// enforceQuota deletes the oldest files over the limit, but never the newest: a
// single recording larger than the limit must not delete itself.
func (m *Manager) enforceQuota() {
	if m.MaxBytes <= 0 {
		return
	}
	files := m.List()
	var total int64
	for _, f := range files {
		total += f.Size
	}
	for i := len(files) - 1; i > 0 && total > m.MaxBytes; i-- {
		p, _ := m.Resolve(files[i].Path)
		if os.Remove(p) == nil {
			total -= files[i].Size
			m.log.Info("deleted old recording to stay under the size limit", "file", files[i].Path)
		}
	}
}
