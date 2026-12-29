package adbw

import (
	"os"
	"os/exec"
	"path/filepath"
)

// config holds every path and external program adbw uses. Each one can be
// overridden through an environment variable, which the tests rely on.
type config struct {
	StateDir     string // known phones, locks, the automatic mode's log
	ADB          string // empty when adb is not installed
	DNSSD        string // macOS's mDNS client
	Lsof         string
	Launchctl    string
	AgentsDir    string // ~/Library/LaunchAgents
	ServerPort   string
	RemoteServer bool // adb is pointed at a server adbw must not manage

	AllowLoopback bool // tests only: phones at 127.0.0.1
}

func (c config) PhonesFile() string { return filepath.Join(c.StateDir, "phones.json") }
func (c config) ServerFile() string { return filepath.Join(c.StateDir, "server-"+c.ServerPort+".pid") }
func (c config) LogFile() string    { return filepath.Join(c.StateDir, "auto.log") }

var cfg config

func loadConfig() {
	home, _ := os.UserHomeDir()
	state := envOr("XDG_STATE_HOME", filepath.Join(home, ".local", "state"))
	cfg = config{
		StateDir:     envOr("ADBW_STATE_DIR", filepath.Join(state, "adbw")),
		ADB:          findADB(home),
		DNSSD:        envOr("ADBW_DNSSD", "/usr/bin/dns-sd"),
		Lsof:         envOr("ADBW_LSOF", "/usr/sbin/lsof"),
		Launchctl:    envOr("ADBW_LAUNCHCTL", "/bin/launchctl"),
		AgentsDir:    envOr("ADBW_AGENTS_DIR", filepath.Join(home, "Library", "LaunchAgents")),
		ServerPort:   envOr("ANDROID_ADB_SERVER_PORT", "5037"),
		RemoteServer: os.Getenv("ADB_SERVER_SOCKET") != "" || os.Getenv("ANDROID_ADB_SERVER_ADDRESS") != "",

		AllowLoopback: os.Getenv("ADBW_TEST_LOOPBACK") != "",
	}
}

// findADB looks on PATH, then where Android Studio and Homebrew put adb.
// launchd starts the automatic mode with a bare PATH, so the fixed places
// matter even when adb is on the user's PATH.
func findADB(home string) string {
	if v := os.Getenv("ADBW_ADB"); v != "" {
		return v
	}
	if p, err := exec.LookPath("adb"); err == nil {
		if abs, err := filepath.Abs(p); err == nil {
			return abs
		}
	}
	var places []string
	for _, env := range []string{"ANDROID_HOME", "ANDROID_SDK_ROOT"} {
		if v := os.Getenv(env); v != "" {
			places = append(places, filepath.Join(v, "platform-tools", "adb"))
		}
	}
	places = append(places,
		filepath.Join(home, "Library", "Android", "sdk", "platform-tools", "adb"),
		"/opt/homebrew/bin/adb", "/usr/local/bin/adb")
	for _, p := range places {
		if st, err := os.Stat(p); err == nil && !st.IsDir() && st.Mode()&0o111 != 0 {
			return p
		}
	}
	return ""
}

func envOr(name, fallback string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return fallback
}
