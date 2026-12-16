package config

import (
	"fmt"
	"os"
	"os/exec"
	"testing"
	"time"
)

func TestStaleLockOnlyNamesAGoneHolder(t *testing.T) {
	dir := t.TempDir()
	empty := dir + "/empty.lock"
	os.WriteFile(empty, nil, 0600)
	if staleLock(empty) {
		t.Error("an empty lock file is not stale")
	}
	old := dir + "/old.lock"
	os.WriteFile(old, nil, 0600)
	past := time.Now().Add(-2 * lockGrace)
	os.Chtimes(old, past, past)
	if !staleLock(old) {
		t.Error("an empty lock file past the grace is stale")
	}
	cmd := exec.Command("true")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	cmd.Wait()
	dead := dir + "/dead.lock"
	os.WriteFile(dead, []byte(fmt.Sprint(cmd.Process.Pid)+"\n"), 0600)
	if !staleLock(dead) {
		t.Error("a lock naming a gone pid is stale")
	}
}
