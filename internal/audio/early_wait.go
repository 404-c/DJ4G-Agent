package audio

import (
	"encoding/binary"
	"io"
	"sync"
	"sync/atomic"
)

// Only the QDC prewarmed receive-only stream uses this filter. Process whole
// 20 ms frames, even with short USB reads or a fragmented downstream reader.
// Once the carrier has audio, preserve all subsequent pauses in its cadence.
type waitingStream struct {
	io.ReadCloser
	frame           [FrameBytes]byte
	pending         []byte
	err             error
	carrier         bool
	tone            ringbackTone
	count, fallback atomic.Int64
	save            func(QualityReport)
	once            sync.Once
}

func (s *waitingStream) Read(dst []byte) (int, error) {
	if len(dst) == 0 {
		return 0, nil
	}
	if len(s.pending) == 0 {
		if s.err != nil {
			return 0, s.err
		}
		n, err := io.ReadFull(s.ReadCloser, s.frame[:])
		s.pending, s.err = s.frame[:n], err
		if n == FrameBytes {
			frames := s.count.Add(1)
			if !s.carrier {
				if pcmLevel(s.pending).peak > 32 {
					s.carrier = true
				} else if frames > 40 {
					// Low level local cue after 800 ms of near digital silence.
					// Never mix it with operator speech or send it to the modem.
					if s.tone.offset%(160*250) < 160*50 {
						s.tone.fill(s.pending)
						for i := 0; i < n; i += 2 {
							v := int16(binary.LittleEndian.Uint16(s.pending[i:]))
							binary.LittleEndian.PutUint16(s.pending[i:], uint16(v/4))
						}
						s.fallback.Add(1)
					} else {
						s.tone.offset += n / 2
					}
				}
			}
		}
	}
	n := copy(dst, s.pending)
	s.pending = s.pending[n:]
	if len(s.pending) == 0 {
		return n, s.err
	}
	return n, nil
}

func (s *waitingStream) Close() error {
	err := s.ReadCloser.Close()
	s.once.Do(func() {
		if s.save != nil && s.count.Load() > 0 {
			q := QualityReport{EarlyFrames: s.count.Load(), WaitingFrames: s.fallback.Load()}
			go s.save(q)
		}
	})
	return err
}
