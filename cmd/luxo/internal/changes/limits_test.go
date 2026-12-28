package changes

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"
	"testing/iotest"
)

func TestEncodeRejectsLargeStudioReport(t *testing.T) {
	report := Report{Title: strings.Repeat("a", MaxReportBytes)}
	var out bytes.Buffer
	if err := Write(&out, report); !errors.Is(err, ErrReportTooLarge) || out.Len() != 0 {
		t.Fatalf("large output reached stdout: %d bytes / %v", out.Len(), err)
	}
}

func TestReadLimitExactBoundary(t *testing.T) {
	if data, err := readLimited(strings.NewReader("1234"), 4); err != nil || string(data) != "1234" {
		t.Fatalf("reader rejected its exact limit: %q / %v", data, err)
	}
	if data, err := readLimited(strings.NewReader("12345"), 4); !errors.Is(err, errInputLimit) || len(data) != 0 {
		t.Fatalf("reader returned partial content: %q / %v", data, err)
	}
}

func TestEncodeFitsExactlyIncludingNewline(t *testing.T) {
	var small bytes.Buffer
	if err := Write(&small, Report{Title: "x"}); err != nil {
		t.Fatal(err)
	}
	size := MaxReportBytes - small.Len() + 1
	var out bytes.Buffer
	if err := Write(&out, Report{Title: strings.Repeat("x", size)}); err != nil || out.Len() != MaxReportBytes {
		t.Fatalf("exact Studio import limit %d / %v", out.Len(), err)
	}
	out.Reset()
	if err := Write(&out, Report{Title: strings.Repeat("x", size+1)}); !errors.Is(err, ErrReportTooLarge) || out.Len() != 0 {
		t.Fatalf("newline allowed oversized report %d / %v", out.Len(), err)
	}
}

func TestReadAndEncodeErrorsDoNotPermitPartialBytes(t *testing.T) {
	if data, err := readLimited(failingReader{}, 8); data != nil || !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("unexpected partial read %q / %v", data, err)
	}
	var out bytes.Buffer
	if err := Write(&out, Report{Title: string([]byte{0xff})}); err == nil || out.Len() != 0 {
		t.Fatalf("invalid UTF-8 reached output: %q / %v", out.Bytes(), err)
	}
}

type failingReader struct{}

func (failingReader) Read(data []byte) (int, error) {
	data[0] = 'a'
	return 1, io.ErrUnexpectedEOF
}

func TestDecodeTestRequestValidatesTheWholeInput(t *testing.T) {
	const valid = `{"format":1,"target":{"cases":{"one":{"entries":[],"inputs":{}}}}}`
	padding := strings.Repeat(" ", MaxReportBytes-len(valid))
	for _, sample := range []struct {
		name  string
		input io.Reader
		want  error
	}{
		{"EOF with bytes", iotest.DataErrReader(strings.NewReader(valid)), nil},
		{"exact limit", io.MultiReader(strings.NewReader(valid), strings.NewReader(padding)), nil},
		{"extra whitespace", io.MultiReader(strings.NewReader(valid), strings.NewReader(padding), strings.NewReader(" ")), errInputLimit},
		{"invalid oversized", io.MultiReader(strings.NewReader("[]"), strings.NewReader(padding), strings.NewReader(valid)), errInputLimit},
		{"trailing value", strings.NewReader(valid + "{}"), errRunnerInput},
		{"duplicate format", strings.NewReader(strings.Replace(valid, `"format":1`, `"format":1,"format":1`, 1)), errRunnerInput},
		{"unknown field", strings.NewReader(strings.Replace(valid, `"format":1`, `"unknown":1,"format":1`, 1)), errRunnerInput},
		{"read failure", io.MultiReader(strings.NewReader(valid), failingReader{}), io.ErrUnexpectedEOF},
		{"read failure after invalid syntax", io.MultiReader(strings.NewReader("[]"), failingReader{}), io.ErrUnexpectedEOF},
	} {
		t.Run(sample.name, func(t *testing.T) {
			request, err := decodeTestRequest(sample.input)
			if !errors.Is(err, sample.want) {
				t.Fatalf("input error = %v, want %v", err, sample.want)
			}
			if sample.want == nil && (request.Format != 1 || len(request.Target.Cases) != 1) {
				t.Fatalf("input was not decoded: %+v", request)
			}
		})
	}
}
