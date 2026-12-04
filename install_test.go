package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestGoInstallFullModulePath reproduces issue #4: `go install
// github.com/tenalisriharsha/go-health-checker@<version>` must work, the
// same way it would for anyone installing the published tool. It builds a
// throwaway file-based module proxy from the current git HEAD (so no
// network access or published release is required) and runs `go install`
// against the module's intended full import path.
//
// Today the module is declared as `module go-health-checker` in go.mod, so
// the proxy's go.mod disagrees with the path it was fetched as, and the
// install fails with a "module declares its path as" error instead of
// producing a working binary.
func TestGoInstallFullModulePath(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}

	const modulePath = "github.com/tenalisriharsha/go-health-checker"
	const version = "v0.0.1-test"

	work := t.TempDir()
	proxyDir := filepath.Join(work, "proxy")
	verDir := filepath.Join(proxyDir, modulePath, "@v")
	if err := os.MkdirAll(verDir, 0o755); err != nil {
		t.Fatalf("mkdir proxy dir: %v", err)
	}

	goMod, err := os.ReadFile("go.mod")
	if err != nil {
		t.Fatalf("read go.mod: %v", err)
	}
	if err := os.WriteFile(filepath.Join(verDir, version+".mod"), goMod, 0o644); err != nil {
		t.Fatalf("write proxy go.mod: %v", err)
	}
	info := `{"Version":"` + version + `","Time":"2024-01-01T00:00:00Z"}`
	if err := os.WriteFile(filepath.Join(verDir, version+".info"), []byte(info), 0o644); err != nil {
		t.Fatalf("write proxy info: %v", err)
	}
	if err := os.WriteFile(filepath.Join(verDir, "list"), []byte(version+"\n"), 0o644); err != nil {
		t.Fatalf("write proxy list: %v", err)
	}

	zipPath := filepath.Join(verDir, version+".zip")
	prefix := modulePath + "@" + version + "/"
	archive := exec.Command("git", "archive", "--format=zip", "--prefix="+prefix, "-o", zipPath, "HEAD")
	if out, err := archive.CombinedOutput(); err != nil {
		t.Fatalf("git archive failed: %v\n%s", err, out)
	}

	gobin := filepath.Join(work, "bin")
	if err := os.MkdirAll(gobin, 0o755); err != nil {
		t.Fatalf("mkdir gobin: %v", err)
	}

	// Isolate the module download cache: it's keyed by module@version and
	// shared across test runs by default, which would otherwise let a
	// stale cached go.mod from an earlier run mask the bug. `go` marks
	// cached files read-only, so clean it up with `go clean -modcache`
	// rather than relying on t.TempDir()'s plain RemoveAll.
	modCache := filepath.Join(work, "modcache")
	t.Cleanup(func() {
		clean := exec.Command("go", "clean", "-modcache")
		clean.Env = append(os.Environ(), "GOMODCACHE="+modCache)
		clean.Run()
	})

	install := exec.Command("go", "install", modulePath+"@"+version)
	install.Env = append(os.Environ(),
		"GOPROXY=file://"+proxyDir,
		"GOSUMDB=off",
		"GOBIN="+gobin,
		"GOFLAGS=-mod=mod",
		"GOMODCACHE="+modCache,
	)
	out, err := install.CombinedOutput()
	if err != nil {
		t.Fatalf("go install %s@%s failed: %v\n%s", modulePath, version, err, out)
	}

	binPath := filepath.Join(gobin, "go-health-checker")
	if _, err := os.Stat(binPath); err != nil {
		t.Fatalf("expected installed binary at %s, got error: %v\noutput:\n%s", binPath, err, out)
	}

	if strings.Contains(string(out), "module declares its path as") {
		t.Fatalf("install reported module path mismatch:\n%s", out)
	}
}
