package audio

import (
	"bufio"
	"bytes"
	"io"
	"strings"
	"testing"
	"testing/iotest"
)

func TestBoundWebGreeting(t *testing.T) {
	b := Bridge{volumePath: "fixture", WebFrame: func(string, bool, []byte) { t.Fatal("audio during handshake") }}
	for _, tc := range []struct {
		greeting string
		app      bool
		id       string
	}{
		{"AIRSIMPCM1\n", false, ""}, {AppPCMHello, true, ""},
		{"AIRSIMWEB1\nmu300-at1-unit-2\n", false, "mu300-at1-unit-2"},
	} {
		pcm := bytes.Repeat([]byte{0x1, 0xf}, 160)
		data := append([]byte(tc.greeting), pcm...)
		for _, src := range []io.Reader{bytes.NewReader(data), iotest.OneByteReader(bytes.NewReader(data))} {
			r := bufio.NewReader(src)
			app, id, err := b.readGreeting(r)
			if err != nil || app != tc.app || id != tc.id {
				t.Fatalf("hello: %t %q %v", app, id, err)
			}
			got, err := io.ReadAll(r)
			if err != nil || !bytes.Equal(got, pcm) {
				t.Fatal("handshake consumed audio")
			}
		}
	}
	for _, id := range []string{"", "\n", "unscoped\n", "mu300-bad\r\n", "mu300-a b\n", "mu300-\n", "mu300-1", "mu300-" + strings.Repeat("f", 101) + "\n", strings.Repeat("1", 5000)} {
		if _, _, err := b.readGreeting(bufio.NewReader(strings.NewReader("AIRSIMWEB1\n" + id))); err == nil {
			t.Fatal("invalid web greeting accepted")
		}
	}
	if _, _, err := new(Bridge).readGreeting(bufio.NewReader(strings.NewReader("AIRSIMWEB1\nmu300-unit\n"))); err == nil {
		t.Fatal("web greeting accepted without integrated recorder")
	}
}
