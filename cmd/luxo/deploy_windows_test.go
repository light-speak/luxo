package main

import (
	"errors"
	"os"
	"strings"
	"testing"
)

func TestDeployComposeReportsWindowsReadOnlyIgnore(t *testing.T) {
	for _, phase := range []string{"first publication", "unchanged deployment", "changed deployment"} {
		t.Run(phase, func(t *testing.T) {
			prepareDeployProject(t, "example.com/deploy-probe")
			writeCoverageFile(t, composeDockerfileIgnore, composeEnvironmentRules)
			if phase != "first publication" {
				if _, err := captureCLIResponse(t, runDeployCompose); err != nil {
					t.Fatal(err)
				}
			}
			if phase == "changed deployment" {
				writeCoverageFile(t, composeYAML, "services: {}\n")
			}
			if err := os.Chmod(composeDockerfileIgnore, 0444); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := os.Chmod(composeDockerfileIgnore, 0644); err != nil {
					t.Error(err)
				}
			})
			before := addProjectSnapshot(t)
			output, err := captureCLIResponse(t, runDeployCompose)
			if !errors.Is(err, os.ErrPermission) || !strings.Contains(err.Error(), "Windows requires write access to flush") ||
				!strings.Contains(err.Error(), composeDockerfileIgnore) || output != "" {
				t.Fatalf("publication accepted a read-only effective ignore: error=%v output=%q", err, output)
			}
			assertAddProjectSnapshot(t, before)
		})
	}
}
