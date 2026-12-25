package main

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"log"
	"os"
	"path/filepath"
	"testing"
)

func recFixture(samples ...int) []byte {
	b := make([]byte, len(samples)*2)
	for i, v := range samples {
		binary.LittleEndian.PutUint16(b[i*2:], uint16(v))
	}
	return b
}

func recTestSource(up, down []byte) recordingSource {
	return recordingSource{bytes.NewReader(up), bytes.NewReader(down), int64(len(up) / 2), int64(len(down) / 2)}
}

func TestRecordingGain(t *testing.T) {
	for _, c := range []struct {
		name  string
		input []byte
		gain  int
	}{
		{"silence", make([]byte, 3200), 1},
		{"low background", bytes.Repeat(recFixture(-60, 60), 480), 1},
		{"isolated transient", append(recFixture(4000), make([]byte, 3200)...), 1},
		{"faint continuous", bytes.Repeat(recFixture(300, -300), 240), 6},
		{"normal", bytes.Repeat(recFixture(8000, -8000), 240), 2},
		{"loud", bytes.Repeat(recFixture(26000, -26000), 240), 1},
		{"full scale", bytes.Repeat(recFixture(-32768, 32767), 240), 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := recTestSource(c.input, nil)
			l, err := p.measure()
			if err != nil || l.localGain != c.gain {
				t.Fatalf("gain=%d want %d, error %v", l.localGain, c.gain, err)
			}
			var local bytes.Buffer
			if err := p.render(l, false, io.Discard, &local, nil); err != nil {
				t.Fatal(err)
			}
			for j := 0; j < len(c.input); j += 2 {
				if recValue(local.Bytes()[j:]) != recValue(c.input[j:])*c.gain {
					t.Fatalf("unexpected sample at %d", j/2)
				}
			}
		})
	}
}

func TestRecordingPeakControl(t *testing.T) {
	// The biggest samples of alternating speakers need not occur together.
	// Only the actual summed peak should determine the fixed track reduction.
	for _, c := range []struct {
		name       string
		u, d       []byte
		gain, peak int
	}{
		{"alternating", bytes.Repeat(recFixture(9000, 0), 320), bytes.Repeat(recFixture(0, -24000), 320), 2, 24000},
		{"overlap", bytes.Repeat(recFixture(8500, -8500, 500, 1500), 160), recFixture(30000, -30000, 200, 0), 2, 47000},
		{"cancellation", bytes.Repeat(recFixture(-8000, 8000), 320), bytes.Repeat(recFixture(16000, -16000), 320), 2, 0},
		{"negative extreme", recFixture(-32768, 32767, 900), recFixture(-32768, 32767), 1, 65536},
		{"remote only", nil, recFixture(-32768, 0, 32767), 1, 32768},
		{"late peak", append(make([]byte, recordBlock*2), recFixture(-18000)...), append(make([]byte, recordBlock*2), recFixture(-20000, 6000)...), 1, 38000},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := recTestSource(c.u, c.d)
			l, err := p.measure()
			if err != nil || l.localGain != c.gain || l.mixPeak != c.peak {
				t.Fatalf("bad measurement %+v, %v", l, err)
			}
			var m, u, d bytes.Buffer
			if err = p.render(l, false, &m, &u, &d); err != nil {
				t.Fatal(err)
			}
			if u.Len() != len(c.u) || !bytes.Equal(d.Bytes(), c.d) || m.Len() != max(len(c.u), len(c.d)) {
				t.Fatal("length or remote samples changed")
			}
			for i := 0; i < m.Len(); i += 2 {
				want := 0
				if i < len(c.u) {
					want = c.gain * recValue(c.u[i:])
				}
				if i < len(c.d) {
					want += recValue(c.d[i:])
				}
				if c.peak > 29204 {
					want = int(int64(want) * 29204 / int64(c.peak))
				}
				if got := recValue(m.Bytes()[i:]); got != want || recMagnitude(got) > 29204 {
					t.Fatalf("sample %d got %d want %d", i/2, got, want)
				}
			}
		})
	}
}

func recStartTestFiles(t *testing.T, u, d []byte) *session {
	t.Helper()
	base := filepath.Join(t.TempDir(), "call-test")
	create := func(suffix string, data []byte) *os.File {
		f, e := os.OpenFile(base+suffix, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if e != nil {
			t.Fatal(e)
		}
		t.Cleanup(func() { _ = f.Close() })
		if _, e = f.Write(data); e != nil {
			t.Fatal(e)
		}
		return f
	}
	return &session{base: base, up: create(".uplink.raw", u), down: create(".downlink.raw", d)}
}

func recAssertFile(t *testing.T, path string, channels int, want []byte) {
	t.Helper()
	b, e := os.ReadFile(path)
	if len(want) == 0 {
		if !errors.Is(e, os.ErrNotExist) {
			t.Fatalf("unexpected file %s", path)
		}
		return
	}
	if e != nil {
		t.Fatal(e)
	}
	fi, e := os.Stat(path)
	if e != nil || fi.Mode().Perm() != 0600 {
		t.Fatal("unexpected WAV permissions")
	}
	u16 := func(i int) int { return int(binary.LittleEndian.Uint16(b[i:])) }
	u32 := func(i int) int { return int(binary.LittleEndian.Uint32(b[i:])) }
	if len(b) != 44+len(want) || string(b[:4]) != "RIFF" || u32(4) != len(b)-8 || string(b[8:16]) != "WAVEfmt " ||
		u32(16) != 16 || u16(20) != 1 || u16(22) != channels || u32(24) != 8000 || u32(28) != 16000*channels ||
		u16(32) != channels*2 || u16(34) != 16 || string(b[36:40]) != "data" || u32(40) != len(want) || !bytes.Equal(b[44:], want) {
		t.Fatalf("WAV header or payload mismatch for %s", path)
	}
}

func TestRecordingStopLAN(t *testing.T) {
	// A fixed 6x gain would clip even the first sample. Check both signs,
	// a partial last block and a shorter phone track with a non-empty tail.
	up := bytes.Repeat(recFixture(8000, -8000), recordBlock/2+5)
	down := append(bytes.Repeat(recFixture(1000, -1000), recordBlock/2+5), recFixture(-30, 30)...)
	s := recStartTestFiles(t, up, down)
	r := recorder{active: s}
	path, err := r.stop()
	if err != nil || path != s.base+".wav" {
		t.Fatalf("stop: %v", err)
	}
	recAssertFile(t, path, 1, append(bytes.Repeat(recFixture(17000, -17000), len(up)/4), recFixture(-30, 30)...))
	recAssertFile(t, s.base+"-local.wav", 1, bytes.Repeat(recFixture(16000, -16000), len(up)/4))
	recAssertFile(t, s.base+"-remote.wav", 1, down)
	recAssertFile(t, s.base+".downlink.raw", 1, nil)
	recAssertFile(t, s.base+".uplink.raw", 1, nil)
	if next, err := r.stop(); err != nil || next != path {
		t.Fatal("duplicate stop not idempotent")
	}
}

func TestRecordingStopCloud(t *testing.T) {
	up := bytes.Repeat(recFixture(8000, -8000), 240)
	down := recFixture(22000, -25000)
	s := recStartTestFiles(t, up, down)
	r := cloudRecorder{base: s.base, up: s.up, down: s.down}
	r.finish(log.New(io.Discard, "", 0))
	stereo := append(recFixture(8000, 22000, -8000, -25000), bytes.Repeat(recFixture(8000, 0, -8000, 0), 239)...)
	recAssertFile(t, s.base+".wav", 2, stereo)
	recAssertFile(t, s.base+"-local.wav", 1, bytes.Repeat(recFixture(16000, -16000), 240))
	recAssertFile(t, s.base+"-remote.wav", 1, down)
	recAssertFile(t, s.base+".downlink.raw", 1, nil)
	recAssertFile(t, s.base+".uplink.raw", 1, nil)
}

func TestRecordingMissingAndPartialTracks(t *testing.T) {
	for _, c := range []struct {
		name                        string
		u, d, master, local, remote []byte
	}{
		{"empty", nil, nil, nil, nil, nil},
		{"local only", recFixture(-50, 6), nil, recFixture(-50, 6), recFixture(-50, 6), nil},
		{"remote only", nil, recFixture(1000), recFixture(1000), nil, recFixture(1000)},
		{"partial last sample", append(recFixture(250), 0xff), recFixture(-100), recFixture(150), recFixture(250), recFixture(-100)},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := recStartTestFiles(t, c.u, c.d)
			r := recorder{active: s}
			path, e := r.stop()
			if e != nil || (path == "") != (len(c.master) == 0) {
				t.Fatalf("unexpected export result %q %v", path, e)
			}
			recAssertFile(t, s.base+".wav", 1, c.master)
			recAssertFile(t, s.base+"-local.wav", 1, c.local)
			recAssertFile(t, s.base+"-remote.wav", 1, c.remote)
		})
	}
}

type recShortWriter struct{}

func (recShortWriter) Write(b []byte) (int, error) { return len(b) - 1, nil }

func TestRecordingFailedExport(t *testing.T) {
	up, down := recFixture(1000), recFixture(-250)
	for _, suffix := range []string{".wav", "-local.wav", "-remote.wav", "-remote.wav.tmp"} {
		t.Run(suffix, func(t *testing.T) {
			s := recStartTestFiles(t, up, down)
			existing := s.base + suffix
			if err := os.WriteFile(existing, []byte("existing"), 0600); err != nil {
				t.Fatal(err)
			}
			r := recorder{active: s}
			if _, e := r.stop(); !errors.Is(e, os.ErrExist) {
				t.Fatalf("got %v", e)
			}
			for path, want := range map[string][]byte{existing: []byte("existing"), s.base + ".uplink.raw": up, s.base + ".downlink.raw": down} {
				if got, e := os.ReadFile(path); e != nil || !bytes.Equal(got, want) {
					t.Fatal("input or existing file changed")
				}
			}
			if files, e := os.ReadDir(filepath.Dir(s.base)); e != nil || len(files) != 3 {
				t.Fatal("partial export left behind")
			}
		})
	}
	p := recTestSource(up, down)
	p.upSamples++
	if _, e := p.measure(); !errors.Is(e, io.ErrUnexpectedEOF) {
		t.Fatal("short input not reported")
	}
	p.upSamples--
	if e := p.render(recordingLevels{localGain: 1}, false, io.Discard, recShortWriter{}, io.Discard); !errors.Is(e, io.ErrShortWrite) {
		t.Fatal("short write not reported")
	}
	for _, channels := range []int{1, 2} {
		limit := int64(^uint32(0)-36) / int64(2*channels)
		if _, e := wavHeader(limit, channels); e != nil {
			t.Fatal(e)
		}
		if _, e := wavHeader(limit+1, channels); e == nil {
			t.Fatal("oversize WAV not rejected")
		}
	}
}
