package filelock

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"
)

// fcntl locks are held per process, so mutual exclusion is checked across
// processes: each child appends its start and end marks while holding the
// lock, and no two intervals may interleave.
func TestLockExcludesOtherProcesses(t *testing.T) {
	if os.Getenv("FILELOCK_CHILD") != "" {
		unlock, err := Lock(os.Getenv("FILELOCK_PATH"))
		if err != nil {
			t.Fatal(err)
		}
		log, _ := os.OpenFile(os.Getenv("FILELOCK_LOG"), os.O_APPEND|os.O_WRONLY, 0)
		log.WriteString("<")
		hold := 20 * time.Millisecond
		if os.Getenv("FILELOCK_REMOVE") != "" {
			hold = 150 * time.Millisecond // long enough for the others to queue on this file
		}
		time.Sleep(hold)
		log.WriteString(">")
		log.Close()
		if os.Getenv("FILELOCK_REMOVE") != "" {
			// Remove the lock file while holding it, as session.Prune does.
			os.Remove(os.Getenv("FILELOCK_PATH"))
		}
		unlock()
		return
	}
	runChildren(t, "TestLockExcludesOtherProcesses", false)
}

// Review P2-5 (second round): a holder may remove the lock file. Processes
// already waiting on the removed file must not take a lock nobody else sees.
func TestLockExcludesAfterTheHolderRemovesTheFile(t *testing.T) {
	if os.Getenv("FILELOCK_CHILD") != "" {
		TestLockExcludesOtherProcesses(t)
		return
	}
	runChildren(t, "TestLockExcludesAfterTheHolderRemovesTheFile", true)
}

func runChildren(t *testing.T, test string, remove bool) {
	t.Helper()
	dir := t.TempDir()
	logPath := filepath.Join(dir, "log")
	os.WriteFile(logPath, nil, 0o644)
	var wg sync.WaitGroup
	for i := range 6 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if remove {
				// Stagger the starts, so some processes wait on a file that
				// is then removed while later ones find a new file.
				time.Sleep(time.Duration(i) * 60 * time.Millisecond)
			}
			cmd := exec.Command(os.Args[0], "-test.run=^"+test+"$")
			cmd.Env = append(os.Environ(), "FILELOCK_CHILD="+strconv.Itoa(i),
				"FILELOCK_PATH="+filepath.Join(dir, "lock"), "FILELOCK_LOG="+logPath)
			if remove {
				cmd.Env = append(cmd.Env, "FILELOCK_REMOVE=1")
			}
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Errorf("child: %v\n%s", err, out)
			}
		}()
	}
	wg.Wait()
	got, _ := os.ReadFile(logPath)
	for i := 0; i < len(got); i += 2 {
		if string(got[i:i+2]) != "<>" {
			t.Fatalf("critical sections overlapped: %s", got)
		}
	}
	if len(got) != 12 {
		t.Fatalf("log %q", got)
	}
}

func TestLockExcludesGoroutinesOfOneProcess(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lock")
	var mu sync.Mutex
	inside, most := 0, 0
	var wg sync.WaitGroup
	for range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			release, err := Lock(path)
			if err != nil {
				t.Error(err)
				return
			}
			mu.Lock()
			inside++
			most = max(most, inside)
			mu.Unlock()
			time.Sleep(time.Millisecond)
			mu.Lock()
			inside--
			mu.Unlock()
			release()
		}()
	}
	wg.Wait()
	if most != 1 {
		t.Fatalf("%d holders at once", most)
	}
}
