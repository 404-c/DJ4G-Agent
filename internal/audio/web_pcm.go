package audio

import (
	"bufio"
	"errors"
	"io"
	"regexp"
)

// WebFrameSink must copy the samples before returning and never wait on storage.
// The call ID comes from the paired local webphone after its session checks.
type WebFrameSink func(callID string, uplink bool, frame []byte)

var webCallID = regexp.MustCompile(`^mu300-[A-Za-z0-9-]{1,100}$`)

func (b *Bridge) readGreeting(r *bufio.Reader) (bool, string, error) {
	var hello [len("AIRSIMPCM1\n")]byte
	if _, err := io.ReadFull(r, hello[:]); err != nil {
		return false, "", err
	}
	switch string(hello[:]) {
	case "AIRSIMPCM1\n":
		return false, "", nil
	case AppPCMHello:
		if b.volumePath != "" {
			return true, "", nil
		}
	case "AIRSIMWEB1\n":
		if b.WebFrame != nil {
			// Bound the read even for a peer that never terminates the line.
			line, err := r.ReadSlice('\n')
			if err == nil && len(line) <= 107 && webCallID.Match(line[:len(line)-1]) {
				return false, string(line[:len(line)-1]), nil
			}
		}
	}
	return false, "", errors.New("invalid local PCM greeting")
}
