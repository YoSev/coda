package fn

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOpenCommandPerOS(t *testing.T) {
	cases := map[string][]string{
		"darwin":  {"open", "/a b.pdf"},
		"windows": {"rundll32", "url.dll,FileProtocolHandler", "/a b.pdf"},
		"linux":   {"xdg-open", "/a b.pdf"},
		"freebsd": {"xdg-open", "/a b.pdf"},
	}
	for goos, want := range cases {
		name, args := openCommand(goos, "/a b.pdf")
		if got := append([]string{name}, args...); strings.Join(got, "|") != strings.Join(want, "|") {
			t.Errorf("%s: got %v, want %v", goos, got, want)
		}
	}
}

// fakeOpener replaces the system opener so tests never open anything.
func fakeOpener(t *testing.T, command string, args ...string) *[]string {
	t.Helper()
	called := &[]string{}
	original := openCommand
	openCommand = func(goos, path string) (string, []string) {
		*called = append(*called, path)
		return command, append(args, path)
	}
	t.Cleanup(func() { openCommand = original })
	return called
}

func openParams(source string) json.RawMessage {
	b, _ := json.Marshal(map[string]string{"source": source})
	return b
}

func TestOpenPassesAbsolutePath(t *testing.T) {
	called := fakeOpener(t, "true")
	dir := t.TempDir()
	file := filepath.Join(dir, "doc with spaces.txt")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)

	res, err := (&fnFile{}).open(context.Background(), openParams("doc with spaces.txt"))
	if err != nil {
		t.Fatal(err)
	}
	want, _ := filepath.EvalSymlinks(file)
	var got string
	json.Unmarshal(res, &got)
	if resolved, _ := filepath.EvalSymlinks(got); resolved != want {
		t.Errorf("result = %s, want %s", got, want)
	}
	if len(*called) != 1 || (*called)[0] != got {
		t.Errorf("opener called with %v, want [%s]", *called, got)
	}
}

func TestOpenMissingFile(t *testing.T) {
	called := fakeOpener(t, "true")
	_, err := (&fnFile{}).open(context.Background(), openParams(filepath.Join(t.TempDir(), "nope.pdf")))
	if err == nil || !os.IsNotExist(err) {
		t.Errorf("expected not-exist error, got %v", err)
	}
	if len(*called) != 0 {
		t.Error("opener must not run for a missing file")
	}
}

func TestOpenReportsOpenerFailure(t *testing.T) {
	fakeOpener(t, "sh", "-c", "echo 'no application knows this file' >&2; exit 1", "sh")
	file := filepath.Join(t.TempDir(), "x.unknown")
	os.WriteFile(file, []byte("x"), 0o600)

	_, err := (&fnFile{}).open(context.Background(), openParams(file))
	if err == nil || !strings.Contains(err.Error(), "no application knows this file") {
		t.Errorf("expected opener error with stderr, got %v", err)
	}
}

func TestOpenMissingSource(t *testing.T) {
	if _, err := (&fnFile{}).open(context.Background(), json.RawMessage(`{}`)); err == nil {
		t.Error("expected an error for a missing source")
	}
}
