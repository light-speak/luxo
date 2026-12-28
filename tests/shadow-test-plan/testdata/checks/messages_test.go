package checks

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	messages "example.com/luxo-shadow/service/messages/luxo"
	"github.com/light-speak/luxo/pkg/lux/api"
)

func TestMain(m *testing.M) {
	status := m.Run()
	if os.Getenv("LUXO_SHADOW_SUITE_FAILURE") == "1" {
		os.Exit(1)
	}
	if status != 0 {
		// A failed assertion and a later teardown failure can both exit 1.
		fmt.Fprintln(os.Stderr, "luxo-shadow: teardown completed")
	}
	os.Exit(status)
}

func TestStatus(t *testing.T) {
	if os.Getenv("LUXO_SHADOW_SKIP") == "1" {
		t.Skip("negative control")
	}
	check(t, `{"$api":"status"}`, `{"data":200}`)
}

func check(t *testing.T, body, want string) {
	t.Helper()
	router := api.NewRouterWithOptions(api.RouterOptions{})
	if err := messages.RegisterSchema(router.Schema); err != nil {
		t.Fatal(err)
	}
	if err := messages.RegisterHandlers(router, nil); err != nil {
		t.Fatal(err)
	}
	if err := router.Prepare(); err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, "/luvia", strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	if response.Code != http.StatusOK || response.Body.String() != want {
		t.Fatalf("status %d, got %s, want %s", response.Code, response.Body.String(), want)
	}
}
