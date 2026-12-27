package builtin

import "testing"

func TestTransportMethods(t *testing.T) {
	for _, namespace := range []string{"http", "json", "request"} {
		if !TransportNamespace(namespace) {
			t.Errorf("missing transport namespace %s", namespace)
		}
	}
	if TransportNamespace("data") {
		t.Fatal("unrelated binding is reserved")
	}
	for name, want := range map[string]string{
		"valid": "Boolean", "Valid": "Boolean", "rawMessage": "JSON", "RawMessage": "JSON", "parse": "", "stringify": "",
	} {
		if got, ok := JSONMethod(name); got != want || ok != (want != "") {
			t.Errorf("%s = %q, %v", name, got, ok)
		}
	}
}
