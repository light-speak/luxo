package checks

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"

	messages "example.com/luxo-shadow/service/messages/luxo"
	"github.com/light-speak/luxo/pkg/lux/api"
)

func TestMain(m *testing.M) {
	peer := os.Getenv("LUXO_SHADOW_PEER")
	if peer == "peer-only" || peer == "peer-and-main" {
		cmd := exec.Command("go", "test", "-v", "-count=1", "./testdata/peer")
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		if err := cmd.Run(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	}
	status := 0
	if peer != "peer-only" {
		status = m.Run()
	}
	switch os.Getenv("LUXO_SHADOW_SUITE_FAILURE") {
	case "1":
		os.Exit(1)
	case "early-exit":
		os.Exit(0)
	}
	// Record the completion of fixture teardown even when all tests pass.
	fmt.Fprintln(os.Stderr, "luxo-shadow: teardown completed")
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
