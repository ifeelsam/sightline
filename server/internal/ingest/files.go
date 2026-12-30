package ingest

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/ifeelsam/sightline/server/internal/wire"
)

// incoming is a file being received. It survives path switches because it
// belongs to the device, and its .part file survives restarts.
type incoming struct {
	offer   wire.FileOffer
	f       *os.File
	written int64
	final   string
}

// safeName keeps file names to a harmless character set.
func safeName(n string) string {
	n = filepath.Base(n)
	var b strings.Builder
	for _, r := range n {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_', r == '.':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	s := strings.TrimLeft(b.String(), ".")
	if s == "" {
		s = "file"
	}
	return s
}

func (d *device) fileOffer(p *path, payload []byte) {
	var o wire.FileOffer
	if err := json.Unmarshal(payload, &o); err != nil || o.Size < 0 {
		return
	}
	dir := filepath.Join(d.srv.cfg.FilesDir, d.cam.ID)
	if o.Kind == "snapshot" {
		dir = filepath.Join(dir, "snapshots")
	}
	// Never answer "skip" on an error: the phone may then delete its only copy.
	refuse := func(err error) {
		d.srv.log.Error("cannot store a file from the phone", "camera", d.cam.ID, "file", o.Name, "err", err)
		p.w.WriteJSON(wire.TFileAck, wire.FileAck{FileID: o.FileID, Error: "the hub cannot save it: " + err.Error()})
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		refuse(err)
		return
	}
	final := filepath.Join(dir, safeName(o.Name))
	if st, err := os.Stat(final); err == nil && st.Size() == o.Size {
		p.w.WriteJSON(wire.TFileAccept, wire.FileAccept{FileID: o.FileID, Skip: true})
		d.srv.log.Info("phone file already here", "camera", d.cam.ID, "file", final)
		return
	}
	part := final + ".part"
	f, err := os.OpenFile(part, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		refuse(err)
		return
	}
	st, _ := f.Stat()
	off := st.Size()
	if off > o.Size {
		f.Truncate(0)
		off = 0
	}
	d.mu.Lock()
	if old := d.files[o.FileID]; old != nil && old.f != nil {
		old.f.Close()
	}
	d.files[o.FileID] = &incoming{offer: o, f: f, written: off, final: final}
	d.mu.Unlock()
	p.w.WriteJSON(wire.TFileAccept, wire.FileAccept{FileID: o.FileID, Offset: off})
}

func (d *device) fileChunk(payload []byte) error {
	id, off, data, err := wire.ParseChunk(payload)
	if err != nil {
		return err
	}
	d.mu.Lock()
	in := d.files[id]
	d.mu.Unlock()
	if in == nil {
		return fmt.Errorf("chunk for unknown file %d", id)
	}
	if int64(off) != in.written {
		return fmt.Errorf("chunk at %d, expected %d (will resume on next offer)", off, in.written)
	}
	if in.written+int64(len(data)) > in.offer.Size {
		return errors.New("file larger than offered")
	}
	if _, err := in.f.WriteAt(data, int64(off)); err != nil {
		return err
	}
	in.written += int64(len(data))
	return nil
}

func (d *device) fileDone(p *path, payload []byte) {
	var v struct {
		FileID uint32 `json:"file_id"`
	}
	if json.Unmarshal(payload, &v) != nil {
		return
	}
	d.mu.Lock()
	in := d.files[v.FileID]
	delete(d.files, v.FileID)
	d.mu.Unlock()
	if in == nil {
		return
	}
	// Checking a long recording takes many seconds; the live stream arrives on
	// this same connection and must not wait for it.
	go d.fileCheck(p, in)
}

// fileCheck verifies a complete upload, puts it in place and tells the phone.
func (d *device) fileCheck(p *path, in *incoming) {
	ack := wire.FileAck{FileID: in.offer.FileID}
	defer func() { p.w.WriteJSON(wire.TFileAck, ack) }()
	if in.written != in.offer.Size {
		in.f.Close()
		ack.Error = fmt.Sprintf("incomplete: %d of %d bytes", in.written, in.offer.Size)
		return
	}
	if in.offer.SHA256 != "" {
		in.f.Seek(0, io.SeekStart)
		h := sha256.New()
		if _, err := io.Copy(h, in.f); err != nil || hex.EncodeToString(h.Sum(nil)) != strings.ToLower(in.offer.SHA256) {
			in.f.Close()
			os.Remove(in.f.Name())
			ack.Error = "checksum mismatch; send it again"
			return
		}
	}
	in.f.Close()
	if err := os.Rename(in.f.Name(), in.final); err != nil {
		ack.Error = err.Error()
		return
	}
	ack.OK = true
	d.srv.log.Info("received file from phone", "camera", d.cam.ID, "kind", in.offer.Kind, "file", in.final, "bytes", in.offer.Size)
	if d.srv.cfg.OnFile != nil {
		d.srv.cfg.OnFile(d.cam.ID, in.offer.Kind, in.final)
	}
}
