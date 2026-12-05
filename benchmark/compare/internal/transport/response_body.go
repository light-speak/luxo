package transport

import (
	"errors"
	"io"
)

var errResponseSize = errors.New("invalid response length")

// Diagnostic candidate only. The declared length is a bounded allocation hint,
// not proof of a complete HTTP response; the underlying reader must reach EOF.
func readSizedResponse(r io.Reader, length int64) ([]byte, error) {
	if length > maxMessage {
		return nil, errResponseSize
	}
	if length < 0 {
		data, err := io.ReadAll(io.LimitReader(r, maxMessage+1))
		if err != nil {
			return nil, err
		}
		if len(data) > maxMessage {
			return nil, errResponseSize
		}
		return data, nil
	}
	data := make([]byte, int(length)+1)
	n, stalls := 0, 0
	for {
		m, err := r.Read(data[n:])
		n += m
		if n > int(length) {
			return nil, errResponseSize
		}
		if err == io.EOF {
			if n != int(length) {
				return nil, io.ErrUnexpectedEOF
			}
			return data[:n], nil
		}
		if err != nil {
			return nil, err
		}
		if m == 0 {
			stalls++
		} else {
			stalls = 0
		}
		if stalls == 100 {
			return nil, io.ErrNoProgress
		}
	}
}
