package launchers

import (
	"io"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/nwverse/persona/server/internal/node/machineops/launchers"
)

func TestClaudePowerShellModelSettingsReuseOpenFile(t *testing.T) {
	dir := t.TempDir()
	payload := []byte(`{"env":{"FIXTURE":"one"}}`)
	path, err := launchers.WriteModelSettings(dir, "policy", payload)
	if err != nil {
		t.Fatal(err)
	}
	held, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	before, err := held.Stat()
	if err != nil {
		t.Fatal(err)
	}
	again, err := launchers.WriteModelSettings(dir, "policy", payload)
	if err != nil || again != path {
		t.Fatalf("same-byte open settings were replaced: %s %v", again, err)
	}
	after, err := os.Stat(path)
	if err != nil || !os.SameFile(before, after) {
		t.Fatal("identical settings changed the open file identity")
	}
	got, err := io.ReadAll(held)
	if err != nil || string(got) != string(payload) {
		t.Fatal("the existing reader lost its data")
	}
	if ok, err := launchers.ReuseModelSettings(path, []byte(`{"env":{"FIXTURE":"two"}}`)); ok || err != nil {
		t.Fatal("different bytes were accepted as committed policy")
	}
	if ok, err := launchers.ReuseModelSettings(filepath.Join(dir, "absent.json"), payload); ok || err != nil {
		t.Fatal("absent settings were accepted")
	}
	if runtime.GOOS != "windows" && after.Mode().Perm() != 0600 {
		t.Fatal("private file mode was lost")
	}
}
