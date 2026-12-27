package builtin

// TransportNamespace reports reserved namespaces handled at the transport boundary.
func TransportNamespace(namespace string) bool {
	return namespace == "http" || namespace == "json" || namespace == "request"
}

// JSONMethod describes the encoding/json calls produced by the existing Go backend.
func JSONMethod(name string) (result string, ok bool) {
	switch name {
	case "valid", "Valid":
		return "Boolean", true
	case "rawMessage", "RawMessage":
		return "JSON", true
	default:
		return "", false
	}
}
