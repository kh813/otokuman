package main

import (
	"testing"
)

func TestInvalidCLIOptionsAndExtraArgsRejected(t *testing.T) {
	cases := []struct {
		name string
		args []string
	}{
		{"unknown subcommand", []string{"nonexistent"}},
		{"unknown root flag", []string{"--force-upgrade"}},
		{"unknown serve flag", []string{"serve", "--bogus"}},
		{"extra serve positional arg", []string{"serve", "extra"}},
		{"unknown check flag", []string{"check", "--bogus"}},
		{"extra check arg", []string{"check", "extra"}},
		{"unknown backup flag", []string{"backup", "--bogus"}},
		{"extra backup arg", []string{"backup", "extra"}},
		{"unknown selftest flag", []string{"selftest", "--bogus"}},
		{"extra selftest arg", []string{"selftest", "extra"}},
		{"unknown update flag", []string{"update", "--bogus"}},
		{"extra update arg", []string{"update", "check"}},
		{"unknown install flag", []string{"install", "--bogus"}},
		{"unknown uninstall flag", []string{"uninstall", "--bogus"}},
		{"unknown version flag", []string{"version", "--bogus"}},
		{"extra version arg", []string{"version", "extra"}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if code := run(tc.args); code != 2 {
				t.Errorf("run(%v) = %d, want exit code 2", tc.args, code)
			}
		})
	}

	// Valid short flags work cleanly
	if code := run([]string{"-v"}); code != 0 {
		t.Errorf("run([-v]) = %d, want 0", code)
	}
	if code := run([]string{"--help"}); code != 0 {
		t.Errorf("run([--help]) = %d, want 0", code)
	}
}
