package service

import (
	"strings"
	"testing"
)

func TestRender(t *testing.T) {
	s := Spec{Exe: "/opt/fleet/fleet-daemon", Args: []string{"run", "--log", "/home/me/my logs/d.log"},
		Env: []string{"AGENT_FLEET_HOME=/home/me/.fleet"}, LogFile: "/home/me/d.log"}

	path, unit, err := Render("linux", s)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`ExecStart=/opt/fleet/fleet-daemon run --log "/home/me/my logs/d.log"`,
		"Environment=AGENT_FLEET_HOME=/home/me/.fleet", "KillMode=process", "WantedBy=default.target",
	} {
		if !strings.Contains(unit, want) {
			t.Errorf("systemd unit missing %q:\n%s", want, unit)
		}
	}
	if !strings.HasSuffix(strings.ReplaceAll(path, `\`, "/"), ".config/systemd/user/fleet-daemon.service") {
		t.Errorf("unit path: %s", path)
	}

	_, plist, _ := Render("darwin", s)
	for _, want := range []string{"<string>/opt/fleet/fleet-daemon</string>", "<string>run</string>",
		"<key>AGENT_FLEET_HOME</key><string>/home/me/.fleet</string>", "<key>AbandonProcessGroup</key><true/>"} {
		if !strings.Contains(plist, want) {
			t.Errorf("plist missing %q:\n%s", want, plist)
		}
	}

	_, ps, _ := Render("windows", Spec{Exe: `C:\Program Files\fleet\fleet-daemon.exe`, Args: []string{"run"},
		Env: []string{"AGENT_FLEET_HOME=C:\\Users\\me's\\fleet"}, User: `HOST\me`})
	for _, want := range []string{"<LogonTrigger>", `<UserId>HOST\me</UserId>`, "<RestartOnFailure>",
		"-WindowStyle Hidden", `&amp; 'C:\Program Files\fleet\fleet-daemon.exe' 'run'`, `me''s`} {
		if !strings.Contains(ps, want) {
			t.Errorf("task script missing %q:\n%s", want, ps)
		}
	}
}
