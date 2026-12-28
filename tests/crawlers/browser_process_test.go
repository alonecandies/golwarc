//go:build unix

package crawlers_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/alonecandies/golwarc/crawlers"
	"github.com/chromedp/chromedp"
)

func TestPuppeteerBrowser_CloseStopsBrowser(t *testing.T) {
	site := newSite(t)
	// With a timeout and without one: they cancel different contexts.
	for name, timeout := range map[string]time.Duration{"with timeout": time.Minute, "no timeout": 0} {
		t.Run(name, func(t *testing.T) {
			// Chrome's profile goes in TMPDIR, so leftovers are visible.
			tmp := t.TempDir()
			t.Setenv("TMPDIR", tmp)
			client := newPuppeteer(t, timeout)
			visit(t, client, site.URL)
			process := chromedp.FromContext(client.GetContext()).Browser.Process()
			if !alive(process.Pid) {
				t.Fatal("browser is not running")
			}
			pids := append(descendants(t, process.Pid), process.Pid)

			if err := client.Close(); err != nil {
				t.Fatalf("Close() error = %v", err)
			}
			// No waiting: a program may exit as soon as Close returns.
			if alive(process.Pid) {
				t.Error("browser still running when Close() returned")
			}
			if left, _ := filepath.Glob(filepath.Join(tmp, "chromedp-runner*")); len(left) != 0 {
				t.Errorf("Close() left the browser profile behind: %v", left)
			}
			assertExit(t, pids)
		})
	}
}

func TestPlaywrightBrowser_CloseStopsBrowser(t *testing.T) {
	site := newSite(t)
	for name, closeBrowserFirst := range map[string]bool{"running": false, "browser already gone": true} {
		t.Run(name, func(t *testing.T) {
			before := len(descendants(t, os.Getpid()))
			client := newPlaywright(t, crawlers.PlaywrightConfig{})
			goTo(t, client, site.URL)
			if !client.GetBrowser().IsConnected() || client.GetPage().URL() != site.URL+"/" {
				t.Fatal("GetBrowser() or GetPage() is not the live one")
			}
			pids := descendants(t, os.Getpid())
			if len(pids) < before+2 { // the driver and the browser
				t.Fatalf("started processes = %v", pids)
			}
			if closeBrowserFirst {
				run(t, func() error { return client.GetBrowser().Close() })
			}
			run(t, client.Close)
			assertExit(t, pids)
			if err := client.Navigate(site.URL); err == nil {
				t.Error("Navigate() after Close() should fail")
			}
			t.Logf("second Close() = %v", client.Close())
		})
	}
}

// descendants lists the processes started, directly or indirectly, by pid.
// It uses pgrep because ps is setuid and some sandboxes refuse to run it.
func descendants(t *testing.T, pid int) []int {
	t.Helper()
	out, err := exec.Command("pgrep", "-P", strconv.Itoa(pid)).Output()
	if err != nil {
		if exit, ok := err.(*exec.ExitError); ok && exit.ExitCode() == 1 {
			return nil // no children
		}
		t.Skipf("cannot list processes with pgrep: %v", err)
	}
	var all []int
	for _, field := range strings.Fields(string(out)) {
		child, convErr := strconv.Atoi(field)
		if convErr != nil {
			t.Fatal(convErr)
		}
		all = append(all, child)
		all = append(all, descendants(t, child)...)
	}
	return all
}

func alive(pid int) bool { return syscall.Kill(pid, 0) == nil }

// assertExit waits briefly for processes that are already being torn down.
func assertExit(t *testing.T, pids []int) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for _, pid := range pids {
		for alive(pid) {
			if time.Now().After(deadline) {
				t.Errorf("process %d is still running after Close()", pid)
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
}
