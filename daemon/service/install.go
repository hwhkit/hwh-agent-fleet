package service

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"unicode/utf16"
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
		f, err := os.CreateTemp("", "fleet-task-*.xml")
		if err != nil {
			return "", err
		}
		defer os.Remove(f.Name())
		_, err = f.Write(utf16LE(content))
		f.Close()
		if err != nil {
			return "", err
		}
		where := "Task Scheduler: " + TaskName
		if err := run("schtasks.exe", "/Create", "/TN", TaskName, "/XML", f.Name(), "/F"); err != nil {
			return where, err
		}
		return where, run("schtasks.exe", "/Run", "/TN", TaskName)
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
		_ = run("schtasks.exe", "/End", "/TN", TaskName)
		return run("schtasks.exe", "/Delete", "/TN", TaskName, "/F")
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

// utf16LE encodes s with a byte-order mark, the encoding schtasks /XML expects.
func utf16LE(s string) []byte {
	u := utf16.Encode([]rune(s))
	b := make([]byte, 2, 2+2*len(u))
	b[0], b[1] = 0xFF, 0xFE
	for _, c := range u {
		b = append(b, byte(c), byte(c>>8))
	}
	return b
}
