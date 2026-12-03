package cli_test

import (
	"os"
	"testing"
)

// The mocked API suite exercises persisted observations without touching an operator environment.
func TestMain(m *testing.M) {
	root, err := os.MkdirTemp("", "bam-cli-data-")
	if err != nil {
		panic(err)
	}
	if err = os.Setenv("GATEWORK_DATA_HOME", root); err != nil {
		panic(err)
	}
	code := m.Run()
	if err := os.RemoveAll(root); err != nil {
		panic(err)
	}
	os.Exit(code)
}
