package engine

import (
	"net/http"
	"os"
	"testing"
	"time"
)

// The tests make real git repositories. A developer's global git config
// (commit signing, hooks, templates) must not change what they see.
func TestMain(m *testing.M) {
	// Started again as the app of a page test: it answers at this address.
	if addr := os.Getenv("TW_TEST_APP"); addr != "" {
		time.AfterFunc(2*time.Minute, func() { os.Exit(1) }) // never left behind for long
		_ = http.ListenAndServe(addr, http.NotFoundHandler())
		os.Exit(1)
	}
	os.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	os.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	os.Exit(m.Run())
}
