package admin

import (
	"github.com/alpenlogic/number-five/internal/calls"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func TestCodexProbeSecondsCannotOverflowIntoImmediateRestart(t *testing.T) {
	s, e := calls.New(calls.Config{Directory: t.TempDir(), MaxMessageBytes: 4096})
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	r := httptest.NewRequest("POST", "http://admin/maintenance", strings.NewReader(`{"restartInSeconds":18446744074,"estimatedDowntimeSeconds":60}`))
	w := httptest.NewRecorder()
	Handler(s).ServeHTTP(w, r)
	if w.Code != 400 || s.CurrentMaintenance() != nil {
		t.Fatalf("out-of-range seconds accepted: HTTP %d, notice %+v", w.Code, s.CurrentMaintenance())
	}
}
func TestCodexProbeAnActiveAdminSocketCannotBeReplaced(t *testing.T) {
	p := filepath.Join(shortDir(t), "admin", "review.sock")
	a, e := Listen(p)
	if e != nil {
		t.Fatal(e)
	}
	defer a.Close()
	b, e := Listen(p)
	if e == nil {
		b.Close()
		t.Fatal("second listener replaced the active admin socket")
	}
}
