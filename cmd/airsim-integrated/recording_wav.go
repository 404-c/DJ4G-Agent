package main

import (
	"encoding/binary"
	"errors"
	"io"
	"os"
)

// These gains apply only after recording has stopped. Neither the PCM bridge
// nor the user's live volume settings are part of this exporter.
const (
	recordRate    = 8000
	recordWindow  = recordRate / 50 // 20 ms of 16-bit mono PCM
	recordBlock   = recordWindow * 64
	recordMaxGain = 6
	recordTarget  = 20000
	recordCeiling = 29204 // -1 dBFS, applied to the entire mono mix
)

type recordingSource struct {
	up, down               io.ReaderAt
	upSamples, downSamples int64
}

type recordingLevels struct {
	localGain int
	mixPeak   int
}

func recMagnitude(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

// walk reads both files in bounded blocks. A short track is padded only in
// the master. An unexpected read failure must not turn into a silent tail.
func (p recordingSource) walk(consume func(up, down []byte, nUp, nDown int) error) error {
	var up, down [2 * recordBlock]byte
	total := max(p.upSamples, p.downSamples)
	for pos := int64(0); pos < total; pos += recordBlock {
		n := int(min(total-pos, recordBlock)) * 2
		read := func(src io.ReaderAt, samples int64, buf []byte) (int, error) {
			length := int(min(max(samples-pos, 0), recordBlock)) * 2
			clear(buf[length:n])
			if length == 0 {
				return 0, nil
			}
			k, err := src.ReadAt(buf[:length], pos*2)
			if k != length {
				if err == nil || err == io.EOF {
					err = io.ErrUnexpectedEOF
				}
				return 0, err
			}
			if err != nil && err != io.EOF {
				return 0, err
			}
			return length, nil
		}
		u, err := read(p.up, p.upSamples, up[:])
		if err != nil {
			return err
		}
		d, err := read(p.down, p.downSamples, down[:])
		if err != nil {
			return err
		}
		if err = consume(up[:n], down[:n], u, d); err != nil {
			return err
		}
	}
	return nil
}

func recValue(buf []byte) int {
	return int(int16(binary.LittleEndian.Uint16(buf)))
}

// Measure the actual summed peak at each candidate gain in the same pass.
// This avoids penalizing alternating speakers for peaks that never overlap.
// A click or very quiet background alone should not trigger amplification.
func (p recordingSource) measure() (recordingLevels, error) {
	var peaks [recordMaxGain + 1]int
	var localPeak, active int
	err := p.walk(func(up, down []byte, nUp, nDown int) error {
		var energy int64
		for i := 0; i < len(up); i += 2 {
			u, d := recValue(up[i:]), recValue(down[i:])
			localPeak = max(localPeak, recMagnitude(u))
			if i < nUp {
				energy += int64(u) * int64(u)
				if (i+2)%(2*recordWindow) == 0 {
					if energy >= recordWindow*128*128 {
						active++
					}
					energy = 0
				}
			}
			for gain := 1; gain <= recordMaxGain; gain++ {
				peaks[gain] = max(peaks[gain], recMagnitude(u*gain+d))
			}
		}
		return nil
	})
	if err != nil {
		return recordingLevels{}, err
	}
	gain := 1
	if localPeak >= 200 && active >= 3 {
		gain = min(recordMaxGain, max(1, recordTarget/localPeak))
	}
	return recordingLevels{localGain: gain, mixPeak: peaks[gain]}, nil
}

// Apply one linked peak reduction for the entire file. No gate, per-frame
// gain changes or clipping at the point where the two speakers overlap.
func (l recordingLevels) mono(local, remote int) int {
	v := local + remote
	if l.mixPeak > recordCeiling {
		v = int(int64(v) * recordCeiling / int64(l.mixPeak))
	}
	return v
}

func recWrite(w io.Writer, b []byte) error {
	if len(b) == 0 {
		return nil
	}
	n, err := w.Write(b)
	if err == nil && n != len(b) {
		return io.ErrShortWrite
	}
	return err
}

func wavHeader(samples int64, channels int) ([]byte, error) {
	if (channels != 1 && channels != 2) || samples < 0 || samples > int64(^uint32(0)-36)/int64(2*channels) {
		return nil, errors.New("invalid recording length")
	}
	h := make([]byte, 44)
	size := uint32(samples * int64(2*channels))
	copy(h, "RIFF")
	binary.LittleEndian.PutUint32(h[4:], 36+size)
	copy(h[8:], "WAVEfmt ")
	binary.LittleEndian.PutUint32(h[16:], 16)
	binary.LittleEndian.PutUint16(h[20:], 1)
	binary.LittleEndian.PutUint16(h[22:], uint16(channels))
	binary.LittleEndian.PutUint32(h[24:], recordRate)
	binary.LittleEndian.PutUint32(h[28:], uint32(recordRate*channels*2))
	binary.LittleEndian.PutUint16(h[32:], uint16(channels*2))
	binary.LittleEndian.PutUint16(h[34:], 16)
	copy(h[36:], "data")
	binary.LittleEndian.PutUint32(h[40:], size)
	return h, nil
}

// The relay's stereo master keeps raw L/R PCM for compatibility. Its local
// export uses the same measured gain as LAN recordings, never a fixed boost.
func (p recordingSource) render(levels recordingLevels, stereo bool, master, local, remote io.Writer) error {
	var mix [4 * recordBlock]byte
	return p.walk(func(up, down []byte, nUp, nDown int) error {
		frameBytes := len(up)
		if stereo {
			frameBytes *= 2
		}
		for i := 0; i < len(up); i += 2 {
			u := recValue(up[i:]) * levels.localGain
			if stereo {
				copy(mix[2*i:2*i+2], up[i:i+2])
				copy(mix[2*i+2:2*i+4], down[i:i+2])
			} else {
				binary.LittleEndian.PutUint16(mix[i:], uint16(levels.mono(u, recValue(down[i:]))))
			}
			binary.LittleEndian.PutUint16(up[i:], uint16(u))
		}
		if err := recWrite(master, mix[:frameBytes]); err != nil {
			return err
		}
		if err := recWrite(local, up[:nUp]); err != nil {
			return err
		}
		return recWrite(remote, down[:nDown])
	})
}

func mixWAV(base string) (string, error) {
	return exportRecording(base, false)
}

func exportRecording(base string, stereo bool) (string, error) {
	up, err := os.Open(base + ".uplink.raw")
	if err != nil {
		return "", err
	}
	defer up.Close()
	down, err := os.Open(base + ".downlink.raw")
	if err != nil {
		return "", err
	}
	defer down.Close()
	ui, err := up.Stat()
	if err != nil {
		return "", err
	}
	di, err := down.Stat()
	if err != nil {
		return "", err
	}
	// The TCP tap can stop between the two bytes of the last sample. Keep
	// all complete samples, without appending a click from the dangling byte.
	p := recordingSource{up, down, ui.Size() / 2, di.Size() / 2}
	samples := max(p.upSamples, p.downSamples)
	if samples == 0 {
		if ui.Size() != 0 || di.Size() != 0 {
			return "", errors.New("incomplete PCM sample")
		}
		return "", nil
	}
	channels := 1
	if stereo {
		channels = 2
	}
	if free := recordFree(up.Name()); free >= 0 && free < reserveBytes+2*(samples*int64(channels)+p.upSamples+p.downSamples)+4096*3 {
		return "", errors.New("insufficient free space to export recording")
	}
	type output struct {
		name     string
		samples  int64
		channels int
		file     *os.File
	}
	files := []output{
		{name: base + ".wav", samples: samples, channels: channels},
		{name: base + "-local.wav", samples: p.upSamples, channels: 1},
		{name: base + "-remote.wav", samples: p.downSamples, channels: 1},
	}
	// No empty sidecars, no half-written WAVs and no overwriting older recordings.
	defer func() {
		for _, f := range files {
			if f.file != nil {
				_ = f.file.Close()
				_ = os.Remove(f.name + ".tmp")
			}
		}
	}()
	for i := range files {
		f := &files[i]
		if f.samples == 0 {
			continue
		}
		h, e := wavHeader(f.samples, f.channels)
		if e != nil {
			return "", e
		}
		if _, e = os.Lstat(f.name); !errors.Is(e, os.ErrNotExist) {
			if e == nil {
				e = os.ErrExist
			}
			return "", e
		}
		f.file, e = os.OpenFile(f.name+".tmp", os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if e != nil {
			return "", e
		}
		if e = recWrite(f.file, h); e != nil {
			return "", e
		}
	}
	levels, err := p.measure()
	if err != nil {
		return "", err
	}
	if err = p.render(levels, stereo, files[0].file, files[1].file, files[2].file); err != nil {
		return "", err
	}
	for _, f := range files {
		if f.file == nil {
			continue
		}
		if err = f.file.Sync(); err != nil {
			return "", err
		}
		if err = f.file.Close(); err != nil {
			return "", err
		}
	}
	// Publish the master last, after both non-empty tracks are safely closed.
	for i := len(files) - 1; i >= 0; i-- {
		f := &files[i]
		if f.file == nil {
			continue
		}
		if err = os.Rename(f.name+".tmp", f.name); err != nil {
			return "", err
		}
		f.file = nil
	}
	return files[0].name, nil
}
