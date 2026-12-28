package main

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func buildBough(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "bough")
	out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput()
	if err != nil {
		t.Fatalf("building bough: %v\n%s", err, out)
	}
	return bin
}

func runBough(t *testing.T, bin string, args ...string) (string, error) {
	t.Helper()
	out, err := exec.Command(bin, args...).CombinedOutput()
	return string(out), err
}

func TestCrashRefusesToDeleteExistingStoreWithoutForce(t *testing.T) {
	bin := buildBough(t)
	db := filepath.Join(t.TempDir(), "data.db")

	if out, err := runBough(t, bin, "set", "-db", db, "kept", "value"); err != nil {
		t.Fatalf("set: %v\n%s", err, out)
	}

	out, err := runBough(t, bin, "crash", "-db", db, "-n", "0")
	if err == nil {
		t.Fatalf("crash without -force succeeded: %s", out)
	}
	if !strings.Contains(out, "-force") || !strings.Contains(out, db) {
		t.Fatalf("refusal should name -force and %s: %s", db, out)
	}

	out, err = runBough(t, bin, "get", "-db", db, "kept")
	if err != nil || strings.TrimSpace(out) != "value" {
		t.Fatalf("store was modified without -force: %q err=%v", out, err)
	}
}

func TestCrashForceRunsDemoOnExistingStore(t *testing.T) {
	bin := buildBough(t)
	db := filepath.Join(t.TempDir(), "data.db")

	if out, err := runBough(t, bin, "set", "-db", db, "kept", "value"); err != nil {
		t.Fatalf("set: %v\n%s", err, out)
	}

	out, err := runBough(t, bin, "crash", "-db", db, "-n", "1", "-force")
	if err != nil {
		t.Fatalf("crash with -force failed: %v\n%s", err, out)
	}
}
