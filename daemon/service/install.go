package service

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
)

// Install writes the service definition and starts the service.
func Install(s Spec) (string, error) {
	path, content, err := Render(CurrentOS, s)
	if err != nil {
		return "", err
	}
	switch CurrentOS {
	case "linux":
		if err := writeFile(path, content); err != nil {
			return "", err
		}
		if err := run("systemctl", "--user", "daemon-reload"); err != nil {
			return path, err
		}
		if err := run("systemctl", "--user", "enable", "--now", Name+".service"); err != nil {
			return path, err
		}
		return path, nil
	case "darwin":
		if err := writeFile(path, content); err != nil {
			return "", err
		}
		domain := "gui/" + strconv.Itoa(os.Getuid())
		_ = run("launchctl", "bootout", domain, path) // replace a previous install
		if err := run("launchctl", "bootstrap", domain, path); err != nil {
			return path, err
		}
		return path, nil
	case "windows":
		return "Task Scheduler: " + TaskName, run("powershell.exe", "-NoProfile", "-NonInteractive", "-Command", content)
	}
	return "", fmt.Errorf("unsupported OS %s", CurrentOS)
}

// Uninstall stops the service and removes its definition. Running session
// runners are left alone (they are detached and finish on their own).
func Uninstall() error {
	path, _, err := Render(CurrentOS, Spec{})
	if err != nil {
		return err
	}
	switch CurrentOS {
	case "linux":
		_ = run("systemctl", "--user", "disable", "--now", Name+".service")
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return err
		}
		return run("systemctl", "--user", "daemon-reload")
	case "darwin":
		_ = run("launchctl", "bootout", "gui/"+strconv.Itoa(os.Getuid()), path)
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	case "windows":
		_ = run("powershell.exe", "-NoProfile", "-NonInteractive", "-Command",
			"Stop-ScheduledTask -TaskName "+psQuote(TaskName)+" -ErrorAction SilentlyContinue")
		return run("powershell.exe", "-NoProfile", "-NonInteractive", "-Command",
			"Unregister-ScheduledTask -TaskName "+psQuote(TaskName)+" -Confirm:$false")
	}
	return fmt.Errorf("unsupported OS %s", CurrentOS)
}

func writeFile(path, content string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(content), 0o644)
}

func run(name string, args ...string) error {
	out, err := exec.Command(name, args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s %v: %v: %s", name, args, err, out)
	}
	return nil
}
