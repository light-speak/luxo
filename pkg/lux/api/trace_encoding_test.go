package api

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/light-speak/luxo/pkg/lux/codec"
)

func TestDebugTraceVersionUsesMatchingByteBudget(t *testing.T) {
	for version := byte(1); version < debugTraceVersion; version++ {
		if err := validateDebugTraceByteBudget(version, MaxDebugResponseTraceBytes+1); err != nil {
			t.Fatalf("historical version %d lost support: %v", version, err)
		}
	}
	if err := validateDebugTraceByteBudget(debugTraceVersion, MaxDebugResponseTraceBytes); err != nil {
		t.Fatal("the inclusive byte limit was rejected", err)
	}
	if err := validateDebugTraceByteBudget(debugTraceVersion, MaxDebugResponseTraceBytes+1); err == nil {
		t.Fatal("the current decoder accepted a size its encoder rejects")
	}
}

func TestDebugTraceKeepsPublicSnapshotSpanCounts(t *testing.T) {
	span := DebugSpan{DebugSpanMeta: DebugSpanMeta{Name: "table", Category: "db"}}
	spans := make([]DebugSpan, maxDebugTraceSpans+1)
	for index := range spans {
		spans[index] = span
		spans[index].ID = uint32(index + 1)
	}
	snapshot := DebugTraceSnapshot{TraceID: "public-trace", Spans: spans}
	value, err := EncodeDebugTraceHeader(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	got, err := DecodeDebugTraceHeader(value)
	if err != nil || len(got.Spans) != len(spans) || got.Spans[len(spans)-1] != spans[len(spans)-1] {
		t.Fatalf("public snapshot did not round trip: spans=%d, error=%v", len(got.Spans), err)
	}
}

func TestDebugTraceHeaderKeepsCurrentBoundaryAndHistoricalValues(t *testing.T) {
	snapshot := DebugTraceSnapshot{TraceID: strings.Repeat("t", MaxDebugResponseTraceBytes-32)}
	raw, err := EncodeDebugTrace(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	snapshot.TraceID += strings.Repeat("t", MaxDebugResponseTraceBytes-len(raw))
	value, err := EncodeDebugTraceHeader(snapshot)
	if err != nil || len(value) != base64.RawURLEncoding.EncodedLen(MaxDebugResponseTraceBytes) {
		t.Fatalf("invalid boundary fixture: size=%d, error=%v", len(value), err)
	}
	decoded, err := DecodeDebugTraceHeader(value + "\r\n")
	if err != nil || decoded.TraceID != snapshot.TraceID {
		t.Fatalf("exact boundary lost through header: size=%d, error=%v", len(decoded.TraceID), err)
	}

	snapshot.TraceID += " historical"
	legacy := encodeDebugTraceBeforeTextErrors(snapshot)
	decoded, err = DecodeDebugTraceHeader(base64.RawURLEncoding.EncodeToString(legacy))
	if err != nil || decoded.TraceID != snapshot.TraceID {
		t.Fatalf("historical header was rejected: size=%d, error=%v", len(decoded.TraceID), err)
	}
}

func TestDebugTraceRejectsOutOfBudgetInputBeforeParsing(t *testing.T) {
	data := make([]byte, MaxDebugResponseTraceBytes+1)
	data[0] = debugTraceVersion
	if _, err := DecodeDebugTrace(data); !errors.Is(err, errDebugTraceByteBudget) {
		t.Fatal("raw trace did not apply the byte budget first", err)
	}
	value := base64.RawURLEncoding.EncodeToString(data)
	if _, err := DecodeDebugTraceHeader(value); !errors.Is(err, errDebugTraceByteBudget) {
		t.Fatal("trace header did not apply the byte budget first", err)
	}
}

func TestDebugTraceLargeHeaderValidatesBase64AndVersion(t *testing.T) {
	padding := strings.Repeat("\n", base64.RawURLEncoding.EncodedLen(MaxDebugResponseTraceBytes)+1)
	valid, err := EncodeDebugTraceHeader(DebugTraceSnapshot{TraceID: strings.Repeat("p", 2048)})
	if err != nil {
		t.Fatal(err)
	}
	for name, prefix := range map[string]string{
		"empty": "", "invalid alphabet": "!", "invalid version": "AAA", "invalid suffix": valid + "!",
	} {
		if _, err := DecodeDebugTraceHeader(prefix + padding); err == nil {
			t.Errorf("accepted invalid header %s", name)
		}
	}
}

func TestDebugTraceNewlinePaddedHeaderAllocatesOnlyDecodedSize(t *testing.T) {
	snapshot := DebugTraceSnapshot{TraceID: "newline-padded"}
	raw, err := EncodeDebugTrace(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	encoding := base64.RawURLEncoding
	value := encoding.EncodeToString(raw)
	value = value[:1] + "\r\n" + value[1:3] + "\n" + value[3:] + strings.Repeat("\r\n", encoding.EncodedLen(MaxDebugResponseTraceBytes)/2+1)
	data, err := decodeDebugTraceHeaderBytes(value)
	if err != nil || !bytes.Equal(data, raw) || cap(data) != len(raw) {
		t.Fatalf("want %d decoded bytes with matching capacity, got %d/%d: %v", len(raw), len(data), cap(data), err)
	}
}

func TestDebugTraceSpanListFraming(t *testing.T) {
	var encoder codec.Encoder
	encoder.WriteFieldHeader(3)
	if err := encoder.WriteArrayHeader(1); err != nil {
		t.Fatal(err)
	}
	start := len(encoder.Bytes())
	encoder.WriteBytes([]byte("span"))
	payload := encoder.Bytes()
	for _, test := range []struct {
		name string
		end  int
		want []byte
	}{
		{name: "missing value", end: start},
		{name: "truncated value", end: len(payload) - 1},
		{name: "complete value", end: len(payload), want: payload[start:]},
	} {
		t.Run(test.name, func(t *testing.T) {
			data := payload[:test.end]
			dec := codec.NewDecoder(data)
			if !dec.NextField() || dec.FieldID() != 3 {
				t.Fatalf("expected the span-list field, got %d: %v", dec.FieldID(), dec.Err())
			}
			spans, count := readDebugSpanList(dec, data)
			if test.want == nil {
				if spans != nil || count != 0 || dec.Err() == nil {
					t.Fatalf("accepted truncated span framing: %x, count=%d, error=%v", spans, count, dec.Err())
				}
				return
			}
			if !bytes.Equal(spans, test.want) || count != 1 || dec.Err() != nil {
				t.Fatalf("span framing = %x, count=%d, error=%v, want %x and one span", spans, count, dec.Err(), test.want)
			}
		})
	}
}

func TestDebugTraceRejectsOversizedSpanArray(t *testing.T) {
	snapshot := DebugTraceSnapshot{TraceID: "test", Spans: make([]DebugSpan, codec.MaxArrayElements+1)}
	if data, err := EncodeDebugTrace(snapshot); data != nil || !errors.Is(err, codec.ErrInvalidArrayCount) {
		t.Fatal("oversized trace array", len(data), err)
	}
}

func TestDebugTraceRejectsInvalidOptionalText(t *testing.T) {
	snapshot := DebugTraceSnapshot{TraceID: "valid", Spans: []DebugSpan{{DebugSpanMeta: DebugSpanMeta{
		Name: "service.call", Category: "service", Service: "bad\xff",
	}}}}
	if data, err := EncodeDebugTrace(snapshot); !errors.Is(err, codec.ErrInvalidUTF8) || data != nil {
		t.Fatalf("invalid optional service name: %x / %v", data, err)
	}
}

func TestDebugTraceTextErrorPaths(t *testing.T) {
	for _, corrupt := range []func(*DebugSpanMeta){
		func(s *DebugSpanMeta) { s.Name = "\xff" }, func(s *DebugSpanMeta) { s.Category = "\xff" },
		func(s *DebugSpanMeta) { s.Service = "\xff" }, func(s *DebugSpanMeta) { s.Operation = "\xff" },
		func(s *DebugSpanMeta) { s.Field = "\xff" }, func(s *DebugSpanMeta) { s.FieldPath = "\xff" },
		func(s *DebugSpanMeta) { s.Dependency = "\xff" }, func(s *DebugSpanMeta) { s.Selection = "\xff" },
		func(s *DebugSpanMeta) { s.DatabaseBackend = "\xff" }, func(s *DebugSpanMeta) { s.DatabaseName = "\xff" },
		func(s *DebugSpanMeta) { s.DatabaseOperation = "\xff" }, func(s *DebugSpanMeta) { s.DatabaseResource = "\xff" },
		func(s *DebugSpanMeta) { s.Statement = "\xff" }, func(s *DebugSpanMeta) { s.Fingerprint = "\xff" },
		func(s *DebugSpanMeta) { s.ErrorCode = "\xff" },
	} {
		span := DebugSpan{DebugSpanMeta: DebugSpanMeta{Name: "stage", Category: "service"}}
		corrupt(&span.DebugSpanMeta)
		snapshot := DebugTraceSnapshot{TraceID: "valid", Spans: []DebugSpan{span}}
		if data, err := EncodeDebugTrace(snapshot); data != nil || err == nil {
			t.Fatal("partial Binary trace published")
		}
		if data, err := DebugTraceJSON(snapshot); data != "" || err == nil {
			t.Fatal("partial JSON trace published")
		}
		if data, err := EncodeDebugTraceHeader(snapshot); data != "" || err == nil {
			t.Fatal("partial trace header published")
		}
		if data, err := EncodeDebugResponseEnvelope([]byte("business"), snapshot); data != nil || err == nil {
			t.Fatal("partial debug envelope published")
		}
		decoded, err := DecodeDebugTrace(EncodeDebugTraceResult(snapshot))
		if err != nil || !decoded.EncodingFailed || len(decoded.Spans) != 0 {
			t.Fatalf("failure marker: %+v / %v", decoded, err)
		}
	}
	if data, err := EncodeDebugTrace(DebugTraceSnapshot{TraceID: "bad\xff"}); data != nil || err == nil {
		t.Fatal("invalid trace ID accepted")
	}
}

func TestDebugTraceFailureMergeAndSampling(t *testing.T) {
	ctx, trace := WithDebugTrace(context.Background(), "parent")
	_, call := trace.StartSpan(ctx, DebugSpanMeta{Name: "call", Category: "service"})
	trace.MergeSpan(call, DebugTraceSnapshot{EncodingFailed: true})
	trace.FinishSpan(call)
	snapshot := trace.Snapshot()
	decoded, err := DecodeDebugTrace(EncodeDebugTraceResult(snapshot))
	if err != nil || !decoded.EncodingFailed || len(decoded.Spans) != 1 {
		t.Fatalf("merge lost failure: %+v / %v", decoded, err)
	}
	text, err := DebugTraceJSON(snapshot)
	if err != nil || !strings.Contains(text, `"encodingFailed":true`) || !json.Valid([]byte(text)) {
		t.Fatalf("sample lost failure: %s / %v", text, err)
	}
	trace.record(DebugSpan{DebugSpanMeta: DebugSpanMeta{Name: "stage", Category: "service", Statement: "private\xff"}})
	req := httptest.NewRequest(http.MethodPost, "/", nil).WithContext(ctx)
	record := newTraceRecord(req, "ok", nil, time.Now(), time.Millisecond, http.StatusOK)
	if record.StatusCode != 200 || record.Spans != failedDebugTraceJSON {
		t.Fatalf("sample changed business result: %+v", record)
	}
}

func TestDebugTraceHTTPEncodingFailurePreservesResponse(t *testing.T) {
	for _, envelope := range []bool{false, true} {
		for _, fail := range []bool{false, true} {
			router := NewRouter()
			router.SetDevMode(true)
			router.Handle("ping", func(ctx context.Context, req *Request) error {
				DebugTrace(ctx).record(DebugSpan{DebugSpanMeta: DebugSpanMeta{Name: "bad\n\xff", Category: "service"}})
				if fail {
					return errors.New("business failure")
				}
				req.Buf.AppendInt(7)
				return nil
			})
			req := httptest.NewRequest(http.MethodPost, "/luvia", strings.NewReader(`{"$api":"ping"}`))
			req.Header.Set(DebugTraceRequestHeader, "true")
			if envelope {
				req.Header.Set(DebugTraceEnvelopeHeader, "true")
			}
			w := httptest.NewRecorder()
			TraceMiddleware(router).ServeHTTP(w, req)
			body := w.Body.Bytes()
			var snapshot DebugTraceSnapshot
			var err error
			if envelope {
				body, snapshot, err = DecodeDebugResponseEnvelope(body)
			} else {
				snapshot, err = DecodeDebugTraceHeader(w.Header().Get(DebugTraceResponseHeader))
			}
			if err != nil || !snapshot.EncodingFailed {
				t.Fatalf("missing diagnostic failure: %+v / %v", snapshot, err)
			}
			if fail {
				if !json.Valid(body) || !strings.Contains(string(body), `"code":500`) {
					t.Fatalf("business error changed: %s", body)
				}
			} else if w.Code != 200 || string(body) != `{"data":7}` {
				t.Fatalf("business result changed: %d / %s", w.Code, body)
			}
			if fail && w.Code != 500 {
				t.Fatalf("business error status changed: %d", w.Code)
			}
			if w.Header().Get("Server-Timing") != "" {
				t.Fatal("unsafe timing header published")
			}
		}
	}
}

func TestDebugTraceFailureMarkerValidation(t *testing.T) {
	header, encodeErr := EncodeDebugTraceHeader(DebugTraceSnapshot{TraceID: "header"})
	decoded, decodeErr := DecodeDebugTraceHeader(header)
	if encodeErr != nil || decodeErr != nil || decoded.TraceID != "header" {
		t.Fatalf("valid header: %+v / %v / %v", decoded, encodeErr, decodeErr)
	}
	for _, data := range [][]byte{{3, 5, 1, 0}, {4, 5, 1}, {4, 5, 2, 0}, {4, 5, 0, 0}, {4, 5, 1, 0, 0}} {
		if _, err := DecodeDebugTrace(data); err == nil {
			t.Fatalf("malformed failure accepted: %x", data)
		}
	}
	if validServerTiming("bad\x7f") || validServerTiming("bad\n") || validServerTiming("bad\xff") || !validServerTiming("stage\tvalue") {
		t.Fatal("timing header validation")
	}
}

func TestDebugTraceJSONControlCharacters(t *testing.T) {
	snapshot := DebugTraceSnapshot{Spans: []DebugSpan{{DebugSpanMeta: DebugSpanMeta{Name: "stage\x7f", Category: "service"}}}}
	if data, err := DebugTraceJSON(snapshot); err != nil || !json.Valid([]byte(data)) {
		t.Fatalf("trace text is not JSON: %s / %v", data, err)
	}
}

func TestDebugTraceEncodingOwnsOutput(t *testing.T) {
	snapshot := DebugTraceSnapshot{TraceID: "owned", Spans: []DebugSpan{{DebugSpanMeta: DebugSpanMeta{Name: "stage", Category: "service", Statement: "original"}}}}
	first := mustTraceEncode[[]byte](t)(EncodeDebugTrace(snapshot))
	saved := bytes.Clone(first)
	snapshot.Spans[0].Statement = "different"
	second := mustTraceEncode[[]byte](t)(EncodeDebugTrace(snapshot))
	if !bytes.Equal(first, saved) {
		t.Fatal("later encoding modified prior output")
	}
	clear(first)
	decoded, err := DecodeDebugTrace(second)
	if err != nil || decoded.Spans[0].Statement != "different" {
		t.Fatal("outputs share mutable storage")
	}
}

func mustTraceEncode[T string | []byte](t *testing.T) func(T, error) T {
	t.Helper()
	return func(value T, err error) T {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return value
	}
}

func TestDebugTraceInvalidMetadataIsDiagnosticFailure(t *testing.T) {
	valid := DebugSpan{DebugSpanMeta: DebugSpanMeta{Name: "stage", Category: "service"}}
	for _, snapshot := range []DebugTraceSnapshot{
		{}, {TraceID: "valid", Duration: -1},
		{TraceID: "valid", Spans: []DebugSpan{{}}},
		{TraceID: "valid", Spans: []DebugSpan{{DebugSpanMeta: valid.DebugSpanMeta, Start: -1}}},
		{TraceID: "valid", Spans: []DebugSpan{{DebugSpanMeta: valid.DebugSpanMeta, Duration: -1}}},
	} {
		if data, err := EncodeDebugTrace(snapshot); data != nil || err == nil {
			t.Fatal("invalid metadata encoded")
		}
		result, err := DecodeDebugTrace(EncodeDebugTraceResult(snapshot))
		if err != nil || !result.EncodingFailed {
			t.Fatal("metadata failure not isolated")
		}
		if len(snapshot.Spans) > 0 {
			if data, err := DebugTraceJSON(snapshot); data != "" || err == nil {
				t.Fatal("invalid span persisted")
			}
		}
	}
	valid.Statement = strings.Repeat("x", MaxDebugResponseTraceBytes)
	if data, err := EncodeDebugTrace(DebugTraceSnapshot{TraceID: "valid", Spans: []DebugSpan{valid}}); data != nil || err == nil {
		t.Fatal("oversized trace encoded")
	}
}

func FuzzDebugTraceTextEncoding(f *testing.F) {
	for _, value := range []string{"", "東京\ufeff", "\x7f\x00\n", "bad\xff"} {
		f.Add(value)
	}
	f.Fuzz(func(t *testing.T, value string) {
		snapshot := DebugTraceSnapshot{TraceID: "valid", Spans: []DebugSpan{{DebugSpanMeta: DebugSpanMeta{Name: "stage", Category: "service", Service: value}}}}
		binary, binaryErr := EncodeDebugTrace(snapshot)
		text, textErr := DebugTraceJSON(snapshot)
		if !utf8.ValidString(value) {
			if binaryErr == nil || textErr == nil || binary != nil || text != "" {
				t.Fatal("invalid text published")
			}
			return
		}
		if len(value) > MaxDebugResponseTraceBytes/2 {
			return
		}
		if binaryErr != nil || textErr != nil || !json.Valid([]byte(text)) {
			t.Fatalf("valid text rejected: %v / %v", binaryErr, textErr)
		}
		decoded, err := DecodeDebugTrace(binary)
		if err != nil || len(decoded.Spans) != 1 || decoded.Spans[0].Service != value {
			t.Fatal("Binary text changed")
		}
		var spans []struct{ Service string }
		if err := json.Unmarshal([]byte(text), &spans); err != nil || len(spans) != 1 || spans[0].Service != value {
			t.Fatal("JSON text changed")
		}
	})
}
