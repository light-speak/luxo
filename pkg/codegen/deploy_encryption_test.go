package codegen

import (
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/lexer"
	"github.com/light-speak/luxo/pkg/lux/crypto"
	"github.com/light-speak/luxo/pkg/parser"
	"github.com/light-speak/luxo/pkg/semantic"
	"gopkg.in/yaml.v3"
)

func fieldEncryptionDeploymentResult(t *testing.T) *semantic.Result {
	t.Helper()
	sources := []struct{ name, content string }{
		{"origin/vault/model.luxo", "model Vault @noTime { id: Int @id\n secret: String @encrypt }"},
		{"origin/vault/api.luxo", "api version(): Int { return 1 }"},
		{"origin/plain.luxo", "model PublicNote @noTime { id: Int @id\n signature: String @hash }\nextend Vault { secret: String }"},
	}
	var files []*ast.File
	for _, source := range sources {
		tokens, lexErrors := lexer.New(source.content, source.name).Tokenize()
		file, parseErrors := parser.New(tokens).Parse(source.name)
		if len(lexErrors)+len(parseErrors) != 0 {
			t.Fatal(lexErrors, parseErrors)
		}
		files = append(files, file)
	}
	result := semantic.AnalyzeModules(files)
	if len(result.Errors) != 0 {
		t.Fatal(result.Errors)
	}
	return result
}

func TestComposeFieldEncryptionSecret(t *testing.T) {
	const variable = crypto.FieldKeyEnv
	const name = "luxo_field_encryption_key"
	var compose struct {
		Services map[string]struct {
			Environment map[string]string `yaml:"environment"`
			Secrets     []string          `yaml:"secrets"`
		} `yaml:"services"`
		Secrets map[string]struct {
			Environment string `yaml:"environment"`
		} `yaml:"secrets"`
	}
	files, err := GenerateDeployFilesChecked(fieldEncryptionDeploymentResult(t), "demo", EntryBackends{})
	if err != nil {
		t.Fatal(err)
	}
	if err := yaml.Unmarshal(files.DockerCompose, &compose); err != nil {
		t.Fatal(err)
	}
	if len(compose.Secrets) != 1 || compose.Secrets[name].Environment != variable {
		t.Fatalf("expected one secret sourced from the host environment: %+v", compose.Secrets)
	}
	if _, ok := compose.Services["vault"]; !ok {
		t.Fatal("vault service was not generated")
	}
	for service, value := range compose.Services {
		mount, hasFile := value.Environment[crypto.FieldKeyFileEnv]
		_, hasKey := value.Environment[variable]
		wantsKey := service == "vault"
		if hasKey || hasFile != wantsKey || (len(value.Secrets) != 0) != wantsKey {
			t.Fatalf("unexpected key configuration for %s", service)
		}
		if wantsKey && (mount != "/run/secrets/"+name || len(value.Secrets) != 1 || value.Secrets[0] != name) {
			t.Fatalf("vault secret mount and file environment disagree")
		}
	}
	plain, err := GenerateDeployFilesChecked(makeHelmResult("plain"), "demo", EntryBackends{})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(plain.DockerCompose), "secrets:") || strings.Contains(string(files.Dockerfile), variable) {
		t.Fatal("the ordinary deployment or Dockerfile acquired an encryption setting")
	}
}

func TestHelmFieldEncryptionSecret(t *testing.T) {
	const variable = crypto.FieldKeyEnv
	chart, err := GenerateHelmFilesChecked(fieldEncryptionDeploymentResult(t), "demo", EntryBackends{})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(chart.Files["templates/secret.yaml"]), variable) ||
		strings.Contains(string(chart.Files["templates/configmap.yaml"]), variable) {
		t.Fatal("field key must come exclusively from the existing Secret")
	}
	plain, err := GenerateHelmFilesChecked(makeHelmResult("plain"), "demo", EntryBackends{})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(plain.Files["values.yaml"]), "fieldEncryption:") {
		t.Fatal("ordinary charts must omit the field encryption settings")
	}
	render := renderHelmDeployment(t, chart)
	if output, err := render("module-vault"); err == nil || !strings.Contains(string(output), "set fieldEncryption.existingSecret") {
		t.Fatalf("render must require an explicit Secret name: %v\n%s", err, output)
	}
	for _, name := range []string{"module-vault", "module-plain", "gateway"} {
		data, err := render(name, "--set-string", "fieldEncryption.existingSecret=app-field-encryption,secrets.revision=rotated-2")
		if err != nil {
			t.Fatalf("%s: %v\n%s", name, err, data)
		}
		assertFieldEncryptionDeployment(t, data, name == "module-vault")
	}
}

func assertFieldEncryptionDeployment(t *testing.T, data []byte, needsKey bool) {
	t.Helper()
	var deployment struct {
		Spec struct {
			Template struct {
				Metadata struct {
					Annotations map[string]string
				}
				Spec struct {
					Containers []struct {
						Env []struct {
							Name, Value string
							ValueFrom   struct {
								SecretKeyRef struct {
									Name, Key string
									Optional  bool
								} `yaml:"secretKeyRef"`
							} `yaml:"valueFrom"`
						}
					}
				}
			}
		}
	}
	if err := yaml.Unmarshal(data, &deployment); err != nil {
		t.Fatal(err)
	}
	pod := deployment.Spec.Template
	if pod.Metadata.Annotations["luxo/secret-revision"] != "rotated-2" {
		t.Fatal("the existing Secret rollout revision was lost")
	}
	const variable = crypto.FieldKeyEnv
	refs := 0
	for _, container := range pod.Spec.Containers {
		for _, env := range container.Env {
			if env.Name != variable {
				continue
			}
			refs++
			ref := env.ValueFrom.SecretKeyRef
			if env.Value != "" || ref.Name != "app-field-encryption" || ref.Key != variable || ref.Optional {
				t.Fatal("key must be loaded from a required named Secret")
			}
		}
	}
	if refs > 1 || (refs == 1) != needsKey {
		t.Fatalf("unexpected field key reference count: %d", refs)
	}
}
