package rules

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestFileRules(t *testing.T) {
	// Create temp file and dir for testing
	tempDir, err := os.MkdirTemp("", "gofi-test")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(tempDir)

	tempFile := filepath.Join(tempDir, "test.txt")
	if err := os.WriteFile(tempFile, []byte("test"), 0644); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name    string
		rule    func(ValidatorContext) func(any) error
		valid   []any
		invalid []any
	}{
		{
			name:    "IsFile",
			rule:    IsFile,
			valid:   []any{tempFile},
			invalid: []any{tempDir, "non_existent_file.txt"},
		},
		{
			name:    "IsDir",
			rule:    IsDir,
			valid:   []any{tempDir},
			invalid: []any{tempFile, "non_existent_dir"},
		},
		{
			name:    "IsFilePath",
			rule:    IsFilePath,
			valid:   []any{"/bin/bash", "relative/path/to/file"},
			invalid: []any{"", string([]byte{0})},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			validator := tt.rule(ValidatorContext{Kind: reflect.String})

			for _, val := range tt.valid {
				if err := validator(val); err != nil {
					t.Errorf("%s(%v) expected valid, got error: %v", tt.name, val, err)
				}
			}

			for _, val := range tt.invalid {
				if err := validator(val); err == nil {
					t.Errorf("%s(%v) expected invalid, got nil (valid)", tt.name, val)
				}
			}
		})
	}
}

// file and dir errors never echo the path or the operating system's error,
// so a client cannot learn what exists on the server.
func TestFileRulesErrorsDoNotLeak(t *testing.T) {
	tempDir := t.TempDir()
	tempFile := filepath.Join(tempDir, "secret.txt")
	if err := os.WriteFile(tempFile, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(tempDir, "missing")
	notDir := filepath.Join(tempFile, "child") // ENOTDIR

	isFile := IsFile(ValidatorContext{Kind: reflect.String})
	isDir := IsDir(ValidatorContext{Kind: reflect.String})
	checks := []struct {
		name string
		err  error
	}{
		{"file on dir", isFile(tempDir)},
		{"file on missing", isFile(missing)},
		{"file under a file", isFile(notDir)},
		{"dir on file", isDir(tempFile)},
		{"dir on missing", isDir(missing)},
		{"dir under a file", isDir(notDir)},
	}
	fileErr, dirErr := checks[0].err, checks[3].err
	for i, c := range checks {
		if c.err == nil {
			t.Fatalf("%s: passed", c.name)
		}
		msg := c.err.Error()
		if strings.Contains(msg, tempDir) || strings.Contains(msg, "secret") || strings.Contains(msg, "not a directory") || strings.Contains(msg, "no such file") {
			t.Errorf("%s: error leaks detail: %q", c.name, msg)
		}
		// Every failure of a rule reads the same.
		want := fileErr
		if i >= 3 {
			want = dirErr
		}
		if msg != want.Error() {
			t.Errorf("%s: error %q differs from %q", c.name, msg, want)
		}
	}
}
