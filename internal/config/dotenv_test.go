package config

import (
	"os"
	"path/filepath"
	"testing"
)

func writeEnv(t *testing.T, dir, name, body string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestDotenvBasic(t *testing.T) {
	dir := t.TempDir()
	p := writeEnv(t, dir, ".env", "# comment\nEG_A=one\nexport EG_B=two\nEG_C=\"three\"\nEG_D='four'\nEG_E=value # trailing comment\nEG_F=\nEG_G=has#hash\n")
	if ok, err := LoadDotenv(p); !ok || err != nil {
		t.Fatalf("ok=%v err=%v", ok, err)
	}
	for k, want := range map[string]string{
		"EG_A": "one", "EG_B": "two", "EG_C": "three",
		"EG_D": "four", "EG_E": "value", "EG_F": "", "EG_G": "has#hash",
	} {
		if got := os.Getenv(k); got != want {
			t.Errorf("%s=%q want %q", k, got, want)
		}
		os.Unsetenv(k)
	}
}

func TestDotenvExistingEnvWins(t *testing.T) {
	dir := t.TempDir()
	p := writeEnv(t, dir, ".env", "EG_KEEP=from-file\n")
	t.Setenv("EG_KEEP", "from-shell")
	if _, err := LoadDotenv(p); err != nil {
		t.Fatal(err)
	}
	if got := os.Getenv("EG_KEEP"); got != "from-shell" {
		t.Fatalf("got %q, shell value must win", got)
	}
}

func TestDotenvMissingFileIsNotAnError(t *testing.T) {
	loaded, err := LoadDotenv(filepath.Join(t.TempDir(), "nope.env"))
	if err != nil {
		t.Fatal(err)
	}
	if loaded {
		t.Fatal("missing file should report not loaded")
	}
}

func TestDotenvDoubleQuoteEscapes(t *testing.T) {
	dir := t.TempDir()
	p := writeEnv(t, dir, ".env", "EG_NL=\"a\\nb\"\n")
	if _, err := LoadDotenv(p); err != nil {
		t.Fatal(err)
	}
	defer os.Unsetenv("EG_NL")
	if got := os.Getenv("EG_NL"); got != "a\nb" {
		t.Fatalf("got %q", got)
	}
}

func TestDotenvMalformedLines(t *testing.T) {
	for name, body := range map[string]string{
		"no equals":       "JUSTAKEY\n",
		"unterminated sq": "EG_X='oops\n",
		"unterminated dq": "EG_Y=\"oops\n",
		"trailing junk":   "EG_Z=\"ok\" junk\n",
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			p := writeEnv(t, dir, ".env", body)
			if _, err := LoadDotenv(p); err == nil {
				t.Fatal("expected an error")
			}
		})
	}
}

func TestDotenvCRLFAndBOM(t *testing.T) {
	dir := t.TempDir()
	// A leading BOM plus CRLF line endings, as produced by some Windows
	// editors. The BOM is written from bytes to keep this source file clean.
	p := writeEnv(t, dir, ".env", string([]byte{0xEF, 0xBB, 0xBF})+"EG_CRLF=win\r\n")
	if _, err := LoadDotenv(p); err != nil {
		t.Fatal(err)
	}
	defer os.Unsetenv("EG_CRLF")
	if got := os.Getenv("EG_CRLF"); got != "win" {
		t.Fatalf("got %q", got)
	}
}
