package proc

import (
	"bytes"
	"os"
	"os/exec"
	"testing"
	"time"
)

// The test binary plays both roles: "parent" spawns a "child" that inherits
// stdout and sleeps. cmd.Wait only returns once every holder of the stdout
// pipe has exited, so a fast Wait proves the grandchild died too.
func TestMain(m *testing.M) {
	switch os.Getenv("PROC_TEST_ROLE") {
	case "parent":
		c := exec.Command(os.Args[0])
		c.Env = append(os.Environ(), "PROC_TEST_ROLE=child")
		c.Stdout = os.Stdout
		_ = c.Start()
		os.Stdout.WriteString("started\n")
		time.Sleep(time.Minute)
		os.Exit(0)
	case "child":
		time.Sleep(time.Minute)
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func TestKillTreeReachesGrandchildren(t *testing.T) {
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), "PROC_TEST_ROLE=parent")
	var out bytes.Buffer
	cmd.Stdout = &out
	Prepare(cmd, false)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(1500 * time.Millisecond) // let the grandchild start
	start := time.Now()
	if err := KillTree(cmd); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { cmd.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("grandchild survived KillTree (stdout pipe still open)")
	}
	if time.Since(start) > 15*time.Second {
		t.Fatalf("tree kill took %v", time.Since(start))
	}
}
