package codegen

import (
	"fmt"
	"testing"
)

var benchmarkHelmTemplate []byte
var benchmarkHelmChart *HelmFiles

func BenchmarkSharedRateLimitDeployment(b *testing.B) {
	result := rateLimitDeployResult()
	selection := EntryBackends{Events: "nats", Cache: "redis", RateLimit: "redis"}
	b.Run("Compose", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if _, err := GenerateDeployFilesChecked(result, "shop", selection); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("Helm", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if _, err := GenerateHelmFilesChecked(result, "shop", selection); err != nil {
				b.Fatal(err)
			}
		}
	})
}

func BenchmarkHelmConditionalTemplate(b *testing.B) {
	for _, sample := range []struct {
		name     string
		generate func() []byte
	}{
		{"service_account", generateServiceAccount},
		{"ingress", generateIngress},
	} {
		b.Run(sample.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				benchmarkHelmTemplate = sample.generate()
			}
		})
	}
}

func BenchmarkGenerateHelmFiles(b *testing.B) {
	for _, count := range []int{1, 16} {
		b.Run(fmt.Sprint(count), func(b *testing.B) {
			names := make([]string, count)
			for i := range names {
				names[i] = fmt.Sprintf("module%03d", i)
			}
			result := makeHelmResult(names...)
			b.ReportAllocs()
			for b.Loop() {
				benchmarkHelmChart = GenerateHelmFiles(result, "helm-probe")
			}
		})
	}
}

func BenchmarkHelmModuleOverrides(b *testing.B) {
	for _, sample := range []struct {
		name    string
		modules []string
	}{
		{"case", []string{"Post", "user"}},
		{"collisions", []string{"a_b_", "a__b", "Order_Items", "Order__Items", "Gateway", "_Shop", "Shop_", "Shop___Parts"}},
	} {
		b.Run(sample.name, func(b *testing.B) {
			result := makeHelmResult(sample.modules...)
			b.ReportAllocs()
			for b.Loop() {
				benchmarkHelmChart = GenerateHelmFiles(result, "demo")
			}
		})
	}
}
