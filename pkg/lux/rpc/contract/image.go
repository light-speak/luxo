package contract

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"slices"
	"strings"
)

// The linker retains a single string literal used by --rpc-contract. Reading
// it does not start the target, load plugins, or require a matching host OS.
const (
	imagePrefix   = "\x00LuxoRPC\x00"
	maxImageBytes = 32 << 20
)

func imageRole(gateway bool) byte {
	if gateway {
		return 'G'
	}
	return 'S'
}

func imageEntry(gateway bool) string {
	if gateway {
		return gatewayEntry
	}
	return serviceEntry
}

// EncodeImage builds a record for a gateway (nil services) or one named
// service, even if that service has no methods.
func EncodeImage(services, dependencies map[string][]Method) (string, error) {
	return encodeImage(services, dependencies, maxImageBytes)
}

func encodeImage(services, dependencies map[string][]Method, limit int) (string, error) {
	doc := newManifest(imageEntry(services == nil))
	if len(services) == 1 {
		for name := range services {
			doc.Service = name
		}
	}
	doc.Methods = appendMethods(doc.Methods, services)
	doc.Requires = appendMethods(doc.Requires, dependencies)
	return doc.image(limit)
}

// EncodeImage includes targets with no callable methods, matching readiness.
func (targets GatewayTargets) EncodeImage() (string, error) {
	doc := newManifest(gatewayEntry)
	doc.addTargets(targets)
	return doc.image(maxImageBytes)
}

func (doc contractManifest) image(limit int) (string, error) {
	var b strings.Builder
	b.WriteString(imagePrefix)
	if err := doc.writeTo(&b); err != nil {
		return "", err
	}
	if b.Len()-len(imagePrefix) > limit {
		return "", imageSizeError(limit)
	}
	b.WriteByte(imageRole(doc.Entry == gatewayEntry))
	return b.String(), nil
}

// Cross-check a linked image before exporting. Library callers without
// compiled module images can still inspect their registered declarations.
func (doc contractManifest) export(w io.Writer, image string) error {
	if image == "" {
		return doc.writeTo(w)
	}
	var live bytes.Buffer
	if err := doc.writeTo(&live); err != nil {
		return err
	}
	payload, ok := strings.CutPrefix(image, imagePrefix)
	if !ok || len(payload) != live.Len()+1 || payload[live.Len()] != imageRole(doc.Entry == gatewayEntry) || payload[:live.Len()] != live.String() {
		return fmt.Errorf("%w: embedded manifest differs from registered APIs", ErrMismatch)
	}
	_, err := live.WriteTo(w)
	return err
}

// ReadImage extracts a unique embedded manifest, plus the service names
// required to complete the deployment. An empty service selects the gateway.
// This checks declarations, not the authenticity of the artifact.
func ReadImage(input io.Reader, service string) ([]byte, []string, error) {
	return readImage(input, service, maxImageBytes)
}

func readImage(input io.Reader, service string, limit int) ([]byte, []string, error) {
	r := bufio.NewReaderSize(input, 64<<10)
	found, err := seekImage(r)
	if err != nil {
		return nil, nil, err
	}
	if !found {
		return nil, nil, fmt.Errorf("%w: no embedded RPC manifest", ErrMismatch)
	}
	data, err := readImageDocument(r, limit)
	if err != nil {
		return nil, nil, err
	}
	role, err := r.ReadByte()
	if err != nil || role != imageRole(service == "") {
		return nil, nil, fmt.Errorf("%w: missing or incorrect entry role", ErrMismatch)
	}
	doc, err := parseContract(data)
	if err != nil {
		return nil, nil, err
	}
	if doc.Entry != imageEntry(service == "") || doc.Service != service {
		return nil, nil, fmt.Errorf("%w: expected service %q, got %q", ErrMismatch, service, doc.Service)
	}
	found, err = seekImage(r)
	if err != nil {
		return nil, nil, err
	}
	if found {
		return nil, nil, fmt.Errorf("%w: multiple embedded RPC manifests", ErrMismatch)
	}
	names := make([]string, len(doc.Requires), len(doc.Requires)+len(doc.Probes))
	for i, m := range doc.Requires {
		names[i] = m.Service
	}
	for _, probe := range doc.Probes {
		names = append(names, probe.Service)
	}
	slices.Sort(names)
	return data, slices.Compact(names), nil
}

// Include the opening brace in the search so that a copy of the prefix
// literal in the executable's inspection code cannot match on its own.
func seekImage(r *bufio.Reader) (bool, error) {
	const marker = imagePrefix + "{"
	for {
		block, err := r.Peek(r.Size())
		// A short Peek consumes non-EOF errors even if it also returned
		// bytes. A partial scan cannot establish that a record is unique.
		if err != nil && err != io.EOF {
			return false, err
		}
		if index := bytes.Index(block, []byte(marker)); index >= 0 {
			_, _ = r.Discard(index + len(imagePrefix))
			return true, nil
		}
		if err == io.EOF {
			return false, nil
		}
		_, _ = r.Discard(len(block) - len(marker) + 1)
	}
}

func imageSizeError(limit int) error {
	return fmt.Errorf("%w: embedded RPC manifest exceeds %d bytes", ErrMismatch, limit)
}

func readImageDocument(r *bufio.Reader, limit int) ([]byte, error) {
	var data []byte
	for {
		chunk, err := r.ReadSlice('\n')
		if len(chunk) > limit-len(data) {
			return nil, imageSizeError(limit)
		}
		data = append(data, chunk...)
		if err == nil {
			return data, nil
		}
		if err != bufio.ErrBufferFull {
			return nil, fmt.Errorf("%w: incomplete embedded RPC manifest: %w", ErrMismatch, err)
		}
	}
}
