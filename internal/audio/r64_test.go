package audio

import (
	"bytes"
	"io"
	"testing"
)

type fragmentReader struct{ io.Reader }

func (r fragmentReader) Read(p []byte) (int, error) { return r.Reader.Read(p[:min(17, len(p))]) }

func TestWaitForCarrier(t *testing.T) {
	// Reproduce five seconds of virtually silent downlink, then the first
	// announcement, a normal inter-ring pause and a partial last frame.
	silent := bytes.Repeat([]byte{11, 0}, 160)
	prefix := bytes.Repeat(silent, 251)
	tail := append([]byte{44, 0}, bytes.Repeat(silent, 330)...)
	s := waitingStream{ReadCloser: io.NopCloser(fragmentReader{bytes.NewReader(append(prefix, tail...))})}
	var got bytes.Buffer
	_, err := io.CopyBuffer(&got, &s, make([]byte, 123))
	if err != io.ErrUnexpectedEOF || got.Len() != len(prefix)+len(tail) {
		t.Fatal(err, got.Len())
	}
	b := got.Bytes()
	if !bytes.Equal(b[:40*FrameBytes], prefix[:40*FrameBytes]) || pcmLevel(b[40*FrameBytes:41*FrameBytes]).peak != 2000 || s.fallback.Load() != 50 {
		t.Fatal("cadence or gain")
	}
	if !bytes.Equal(b[len(prefix):], tail) {
		t.Fatal("carrier speech or pauses modified")
	}
}
func TestCarrierPresentNoWait(t *testing.T) {
	first := bytes.Repeat([]byte{50, 0}, 160)
	src := append(first, make([]byte, FrameBytes*500)...)
	s := waitingStream{ReadCloser: io.NopCloser(bytes.NewReader(src))}
	got, err := io.ReadAll(&s)
	if err != nil || !bytes.Equal(got, src) || s.fallback.Load() != 0 {
		t.Fatal("unexpected synthetic ring")
	}
}

func TestLiveReportLifetime(t *testing.T) {
	previous := observer.Load()
	defer observer.Store(previous)
	SetReportObserver(func() string { return "live" }, func(string, QualityReport) {})
	s := &uplinkStats{}
	s.input.frames = 17
	_, finish := beginReport("live", s)
	defer finish()
	if LiveQuality("other") != nil || LiveQuality("live").UpFrames != 17 {
		t.Fatal("wrong session")
	}
	_, closeNew := beginReport("live", &uplinkStats{})
	finish()
	if LiveQuality("live") == nil {
		t.Fatal("old cleanup lost new session")
	}
	closeNew()
	if LiveQuality("live") != nil {
		t.Fatal("stale session")
	}
}
