package main

import (
	"fmt"
	"os"
	"os/exec"
	"testing"
)

func TestRenameConcurrentLabels(t *testing.T) {
	if dir := os.Getenv("AGENTS_TEST_LABEL_DIR"); dir != "" {
		pid := uint32(os.Getpid())
		for i := 0; i < 10; i++ {
			if err := watchSaveName(dir, watchSample{Session: Session{PID: pid}}, watchNameRecord{Name: fmt.Sprint(pid, "-", i)}); err != nil {
				t.Fatal(err)
			}
		}
		return
	}
	dir := t.TempDir()
	children := make([]*exec.Cmd, 2)
	for i := range children {
		c := exec.Command(os.Args[0], "-test.run=^TestRenameConcurrentLabels$")
		c.Env = append(os.Environ(), "AGENTS_TEST_LABEL_DIR="+dir)
		c.Stdout = os.Stdout
		if err := c.Start(); err != nil {
			t.Fatal(err)
		}
		children[i] = c
	}
	for _, c := range children {
		if err := c.Wait(); err != nil {
			t.Error(err)
		}
	}
	names := watchReadNames(dir)
	for _, c := range children {
		pid := uint32(c.Process.Pid)
		key := watchNameKey(watchSample{Session: Session{PID: pid}})
		if names[key].Name != fmt.Sprint(pid, "-9") {
			t.Fatal(names)
		}
	}
}

func TestRenameRepaint(t *testing.T) {
	s := watchSample{Session: Session{PID: 9123456}}
	key := watchNameKey(s)
	watcherRenames.mu.Lock()
	defer watcherRenames.mu.Unlock()
	if watcherRenames.jobs == nil {
		watcherRenames.jobs = make(map[string]*renameJob)
	}
	defer delete(watcherRenames.jobs, key)
	for _, compact := range []bool{false, true} {
		var previous, initial string
		for i, job := range []*renameJob{nil, {review: watchNameReview{Name: "A"}}, {review: watchNameReview{Name: "B"}}, {review: watchNameReview{Name: "B"}, failed: true}, nil} {
			watcherRenames.jobs[key] = job
			watcherRenames.mu.Unlock()
			k := watchPanelRenderKey([]watchEntry{{Sample: s}}, nil, 0, 1, "", 0, 0, 0)
			watcherRenames.mu.Lock()
			if i == 0 {
				initial = k
			}
			if k == previous || i == 4 && k != initial {
				t.Fatalf("compact=%t step=%d", compact, i)
			}
			previous = k
		}
	}
}
