// Package service installs fleet-daemon as a per-user background service
// that starts at login, without administrator rights (V0.4):
//
//	linux   systemd --user unit   ~/.config/systemd/user/fleet-daemon.service
//	darwin  launchd LaunchAgent   ~/Library/LaunchAgents/dev.agentfleet.daemon.plist
//	windows Task Scheduler task   "agent-fleet-daemon" (at logon, hidden window)
//
// A user-level service runs as the person whose agent CLIs are logged in,
// which is exactly what the runners need; it also cannot touch other users.
package service

import (
	"fmt"
	"os"
	osuser "os/user"
	"path/filepath"
	"runtime"
	"strings"
)

// Spec describes what to install.
type Spec struct {
	Exe     string   // absolute path of fleet-daemon
	Args    []string // after the executable, e.g. ["run", "--log", "..."]
	Env     []string // KEY=VALUE pairs to set (e.g. AGENT_FLEET_HOME)
	LogFile string
	User    string // windows: DOMAIN\user or SID for the logon trigger (default: current user's SID)
}

const (
	Name      = "fleet-daemon"
	Label     = "dev.agentfleet.daemon"
	TaskName  = "agent-fleet-daemon"
	unitTmpl  = "[Unit]\nDescription=agent-fleet node daemon\nAfter=network-online.target\nWants=network-online.target\n\n[Service]\nExecStart=%s\n%sRestart=always\nRestartSec=5\n# Runners must outlive daemon restarts (they are detached; keep them).\nKillMode=process\n\n[Install]\nWantedBy=default.target\n"
	plistTmpl = `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key><string>%s</string>
  <key>ProgramArguments</key>
  <array>
%s  </array>
%s  <key>RunAtLoad</key><true/>
  <key>KeepAlive</key><true/>
  <key>ProcessType</key><string>Background</string>
  <key>AbandonProcessGroup</key><true/>
  <key>StandardOutPath</key><string>%s</string>
  <key>StandardErrorPath</key><string>%s</string>
</dict>
</plist>
`
)

// Render returns the service definition file for goos and the path it goes
// to. On Windows the "file" is the PowerShell command that registers the task.
func Render(goos string, s Spec) (path, content string, err error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", "", err
	}
	switch goos {
	case "linux":
		var env strings.Builder
		for _, e := range s.Env {
			env.WriteString("Environment=" + systemdQuote(e) + "\n")
		}
		cmd := systemdQuote(s.Exe)
		for _, a := range s.Args {
			cmd += " " + systemdQuote(a)
		}
		return filepath.Join(home, ".config", "systemd", "user", Name+".service"), fmt.Sprintf(unitTmpl, cmd, env.String()), nil
	case "darwin":
		var args strings.Builder
		for _, a := range append([]string{s.Exe}, s.Args...) {
			args.WriteString("    <string>" + xmlEscape(a) + "</string>\n")
		}
		env := ""
		if len(s.Env) > 0 {
			var b strings.Builder
			b.WriteString("  <key>EnvironmentVariables</key>\n  <dict>\n")
			for _, e := range s.Env {
				k, v, _ := strings.Cut(e, "=")
				b.WriteString("    <key>" + xmlEscape(k) + "</key><string>" + xmlEscape(v) + "</string>\n")
			}
			b.WriteString("  </dict>\n")
			env = b.String()
		}
		log := xmlEscape(s.LogFile)
		return filepath.Join(home, "Library", "LaunchAgents", Label+".plist"),
			fmt.Sprintf(plistTmpl, Label, args.String(), env, log, log), nil
	case "windows":
		return "", windowsTaskXML(s), nil
	}
	return "", "", fmt.Errorf("unsupported OS %s", goos)
}

// windowsTaskXML is a Task Scheduler definition for a logon task that starts
// the daemon with no console window, restarting it on failure. Environment
// variables are set through a hidden PowerShell launcher. It is registered
// with schtasks.exe, which (unlike the ScheduledTasks cmdlets) needs no WMI.
func windowsTaskXML(s Spec) string {
	var launch strings.Builder
	for _, e := range s.Env {
		k, v, _ := strings.Cut(e, "=")
		launch.WriteString(fmt.Sprintf("$env:%s=%s; ", k, psQuote(v)))
	}
	launch.WriteString("& " + psQuote(s.Exe))
	for _, a := range s.Args {
		launch.WriteString(" " + psQuote(a))
	}
	user := s.User
	if user == "" {
		// The SID (user.Current().Uid on Windows) needs no account-name
		// lookup, which some locked-down hosts refuse.
		if u, err := osuser.Current(); err == nil {
			user = u.Uid
		}
	}
	args := "-NoProfile -NonInteractive -WindowStyle Hidden -Command " + psCmdArg(launch.String())
	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-16"?>
<Task version="1.2" xmlns="http://schemas.microsoft.com/windows/2004/02/mit/task">
  <RegistrationInfo><Description>agent-fleet node daemon</Description></RegistrationInfo>
  <Triggers><LogonTrigger><Enabled>true</Enabled><UserId>%[1]s</UserId></LogonTrigger></Triggers>
  <Principals><Principal id="Author"><UserId>%[1]s</UserId><LogonType>InteractiveToken</LogonType><RunLevel>LeastPrivilege</RunLevel></Principal></Principals>
  <Settings>
    <MultipleInstancesPolicy>IgnoreNew</MultipleInstancesPolicy>
    <DisallowStartIfOnBatteries>false</DisallowStartIfOnBatteries>
    <StopIfGoingOnBatteries>false</StopIfGoingOnBatteries>
    <ExecutionTimeLimit>PT0S</ExecutionTimeLimit>
    <StartWhenAvailable>true</StartWhenAvailable>
    <RestartOnFailure><Interval>PT1M</Interval><Count>999</Count></RestartOnFailure>
    <Enabled>true</Enabled>
  </Settings>
  <Actions Context="Author"><Exec><Command>powershell.exe</Command><Arguments>%[2]s</Arguments></Exec></Actions>
</Task>
`, xmlEscape(user), xmlEscape(args))
}

func systemdQuote(s string) string {
	if !strings.ContainsAny(s, " \t\"'\\$%") {
		return s
	}
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, `$`, `$$`, `%`, `%%`)
	return `"` + r.Replace(s) + `"`
}

func xmlEscape(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;").Replace(s)
}

// psQuote single-quotes for PowerShell.
func psQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }

// psCmdArg wraps a script for powershell -Command inside an argument string.
func psCmdArg(s string) string { return `"` + strings.ReplaceAll(s, `"`, `\"`) + `"` }

// CurrentOS is runtime.GOOS, overridable in tests.
var CurrentOS = runtime.GOOS
