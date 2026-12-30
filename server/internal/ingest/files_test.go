package ingest

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ifeelsam/sightline/server/internal/hub"
	"github.com/ifeelsam/sightline/server/internal/wire"
)

func TestFilesFromThePhone(t *testing.T) {
	dir := t.TempDir()
	srv, err := New(Config{HubName: "test", DataDir: dir, FilesDir: filepath.Join(dir, "files")}, hub.New(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	defer ln.Close()
	go srv.Serve(ln)
	conn, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	w, r := wire.NewWriter(conn), wire.NewReader(conn)
	next := func(want byte, v any) {
		t.Helper()
		for {
			m, err := r.Read()
			if err != nil {
				t.Fatal(err)
			}
			if m.Type == wire.TPing {
				continue
			}
			if m.Type != want {
				t.Fatalf("got message %#x %s, want %#x", m.Type, m.Payload, want)
			}
			json.Unmarshal(m.Payload, v)
			return
		}
	}
	w.WriteJSON(wire.THello, wire.Hello{Proto: 1, DeviceID: "phone", PathID: "p", Path: wire.PathADB})
	var hi wire.Welcome
	next(wire.TWelcome, &hi)

	data := bytes.Repeat([]byte("sightline"), 10_000)
	sum := sha256.Sum256(data)
	offer := wire.FileOffer{FileID: 1, Name: "a.mp4", Kind: "recording", Size: int64(len(data)), SHA256: hex.EncodeToString(sum[:])}
	send := func(from int) {
		b := binary.BigEndian.AppendUint64(binary.BigEndian.AppendUint32(nil, offer.FileID), uint64(from))
		w.Write(wire.TFileChunk, 0, append(b, data[from:]...))
		w.WriteJSON(wire.TFileDone, map[string]any{"file_id": offer.FileID})
	}

	// A hub that cannot store the file must say so, never "I have it already".
	folder := filepath.Join(dir, "files", hi.CameraID)
	os.MkdirAll(filepath.Dir(folder), 0o755)
	os.WriteFile(folder, nil, 0o644)
	w.WriteJSON(wire.TFileOffer, offer)
	var ack wire.FileAck
	next(wire.TFileAck, &ack)
	if ack.OK || !strings.Contains(ack.Error, "cannot save") {
		t.Fatalf("ack %+v", ack)
	}
	os.Remove(folder)

	// Resume a partial file, then a complete one is skipped.
	os.MkdirAll(folder, 0o755)
	os.WriteFile(filepath.Join(folder, "a.mp4.part"), data[:1000], 0o644)
	var acc wire.FileAccept
	w.WriteJSON(wire.TFileOffer, offer)
	next(wire.TFileAccept, &acc)
	if acc.Offset != 1000 || acc.Skip {
		t.Fatalf("accept %+v", acc)
	}
	send(1000)
	next(wire.TFileAck, &ack)
	if got, _ := os.ReadFile(filepath.Join(folder, "a.mp4")); !ack.OK || !bytes.Equal(got, data) {
		t.Fatalf("ack %+v, %d bytes stored", ack, len(got))
	}
	w.WriteJSON(wire.TFileOffer, offer)
	next(wire.TFileAccept, &acc)
	if !acc.Skip {
		t.Fatalf("accept %+v", acc)
	}
}
