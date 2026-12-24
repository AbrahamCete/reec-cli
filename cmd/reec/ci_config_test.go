package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRepoConfigAndDocsContracts(t *testing.T) {
	root := filepath.Join("..", "..")

	ciRaw, err := os.ReadFile(filepath.Join(root, ".github", "workflows", "ci.yml"))
	if err != nil {
		t.Fatalf("read ci.yml: %v", err)
	}
	ci := string(ciRaw)
	stepFound := false
	for _, block := range strings.Split(ci, "- name:") {
		if strings.Contains(block, "Windows test") || strings.Contains(block, "windows test") {
			if strings.Contains(block, "GOOS=windows") && strings.Contains(block, "go test -c") {
				stepFound = true
			}
		}
	}
	if !stepFound {
		t.Fatalf("CI workflow is missing a Windows test compile step:\n%s", ci)
	}
	for _, pkg := range []string{"./cmd/reec", "./internal/cli", "./internal/mcp", "./internal/reec", "./internal/jsonstrict"} {
		if !strings.Contains(ci, pkg) {
			t.Fatalf("CI workflow missing package %s", pkg)
		}
	}

	relRaw, err := os.ReadFile(filepath.Join(root, ".github", "workflows", "release.yml"))
	if err != nil {
		t.Fatalf("read release.yml: %v", err)
	}
	rel := string(relRaw)
	for _, want := range []string{
		"go-version: \"1.26\"",
		"actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1",
		"actions/setup-go@d8cbb8045d7f43706b9177cceb36c1f91a6644d5",
		"goreleaser/goreleaser-action@a4f02ab5355a589de60d917a659ce617ed19b3de",
		"version: v2.20.6",
		"6204505950b4ea073865b311a382455fb8e9cbb24aa61c9e1cc9542f2c2532ea",
		"jobs:",
		"verify:",
		"release:",
	} {
		if !strings.Contains(rel, want) {
			t.Fatalf("release workflow missing %q", want)
		}
	}

	// A tag must not publish a target that the release job never compiled first.
	verify, _, _ := strings.Cut(rel, "\n  release:")
	for _, step := range []string{"Compile Windows test binaries", "Cross-compile all release targets"} {
		want := workflowStep(ci, step)
		if want == "" || workflowStep(verify, step) != want {
			t.Errorf("release verify job must run the CI step %q", step)
		}
	}

	docsRaw, err := os.ReadFile(filepath.Join(root, "docs", "reforma-digital-README.md"))
	if err != nil {
		t.Fatalf("read docs: %v", err)
	}
	lines := strings.Count(string(docsRaw), "\n")
	if lines < 45 || lines > 58 {
		t.Fatalf("docs/reforma-digital-README.md line count = %d, want 45..58", lines)
	}
	docs := string(docsRaw)
	if !strings.Contains(docs, "CIMA") || !strings.Contains(docs, "https://www.aemps.gob.es/aviso-legal/") {
		t.Fatal("Spanish docs must distinguish CIMA and cite the AEMPS legal notice")
	}

	gomodRaw, err := os.ReadFile(filepath.Join(root, "go.mod"))
	if err != nil {
		t.Fatalf("read go.mod: %v", err)
	}
	if strings.Contains(string(gomodRaw), "\nrequire") || strings.HasPrefix(string(gomodRaw), "require") {
		t.Fatalf("go.mod must have zero external dependencies:\n%s", string(gomodRaw))
	}
	if !strings.Contains(string(gomodRaw), "go 1.24") {
		t.Fatalf("go.mod must declare go 1.24:\n%s", string(gomodRaw))
	}
}

// workflowStep returns the trimmed body of a named step, or "" when it is absent.
func workflowStep(workflow, name string) string {
	_, rest, found := strings.Cut(workflow, "- name: "+name+"\n")
	if !found {
		return ""
	}
	body, _, _ := strings.Cut(rest, "- name:")
	return strings.TrimSpace(body)
}
