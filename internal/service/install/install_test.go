package install

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A link serves one fetch while it lasts: the first takes the bundle and
// records where it went, the second is told it was used, and an unused one
// past its time is expired. A new link replaces the client's last.
func TestLinksAreSingleUse(t *testing.T) {
	l := New(time.Minute)
	now := time.Now()
	l.now = func() time.Time { return now }
	b := Bundle{ClientID: "c1", Key: "laptop",
		Files: []File{{ClientID: "codex", Client: "Codex", Path: ".codex/config.toml", Body: "x"}}}

	if st := l.StateOf("c1"); st.State != None {
		t.Errorf("before any link: %+v", st)
	}
	token, _, err := l.Create(b)
	if err != nil {
		t.Fatal(err)
	}
	if st := l.StateOf("c1"); st.State != Waiting || st.Token != token {
		t.Errorf("made: %+v", st)
	}
	got, err := l.Take(token, "10.0.0.7", "sh")
	if err != nil || len(got.Files) != 1 || got.Files[0].Body != "x" {
		t.Fatalf("first fetch: %+v, %v", got, err)
	}
	if _, err := l.Take(token, "10.0.0.8", "sh"); !errors.Is(err, ErrUsed) {
		t.Errorf("second fetch: %v, want ErrUsed", err)
	}
	st := l.StateOf("c1")
	if st.State != Used || st.Used == nil || st.Used.IP != "10.0.0.7" || st.Used.Shell != "sh" || st.Token != "" {
		t.Errorf("used: %+v", st)
	}

	// A fresh link, never fetched, expires.
	token, _, _ = l.Create(b)
	now = now.Add(2 * time.Minute)
	if st := l.StateOf("c1"); st.State != Expired {
		t.Errorf("past its time: %+v", st)
	}
	if _, err := l.Take(token, "10.0.0.7", "ps1"); !errors.Is(err, ErrUnknown) {
		t.Errorf("expired fetch: %v", err)
	}
	// A third replaces it: the second's token is no client's link.
	old := token
	token, _, _ = l.Create(b)
	if _, err := l.Take(old, "", "sh"); !errors.Is(err, ErrUnknown) {
		t.Errorf("a replaced token worked: %v", err)
	}
	if _, err := l.Take("nonesuch", "", "sh"); !errors.Is(err, ErrUnknown) {
		t.Errorf("an unknown token: %v", err)
	}
	l.Forget("c1")
	if _, err := l.Take(token, "", "sh"); !errors.Is(err, ErrUnknown) {
		t.Errorf("a forgotten client's token worked: %v", err)
	}
	if _, _, err := l.Create(Bundle{Files: b.Files}); err == nil {
		t.Error("a link with no client was made")
	}
}

// An expired link that was never fetched lets go of its files, which carry the
// client's key, at the next call rather than at the next restart — and still
// says it expired.
func TestAnExpiredLinkDropsItsKey(t *testing.T) {
	l := New(time.Minute)
	now := time.Now()
	l.now = func() time.Time { return now }
	if _, _, err := l.Create(Bundle{ClientID: "c1", Key: "laptop",
		Files: []File{{ClientID: "crush", Client: "crush", Path: ".config/crush/crush.json", Body: "clc_secret"}}}); err != nil {
		t.Fatal(err)
	}
	now = now.Add(2 * time.Minute)
	// Any call sweeps: another client's link being made is one.
	if _, _, err := l.Create(Bundle{ClientID: "c2", Key: "box",
		Files: []File{{ClientID: "crush", Client: "crush", Path: ".config/crush/crush.json", Body: "x"}}}); err != nil {
		t.Fatal(err)
	}
	l.mu.Lock()
	k := l.byClient[linkKey{"c1", false}]
	held := len(k.bundle.Files) > 0 || k.bundle.Key != "" || k.token != ""
	l.mu.Unlock()
	if held {
		t.Error("an expired link still holds its files, key name or token")
	}
	if st := l.StateOf("c1"); st.State != Expired {
		t.Errorf("after the sweep: %+v, want expired", st)
	}
}

// Nothing a bundle names may land outside the home directory.
func TestBundleStaysUnderHome(t *testing.T) {
	for _, p := range []string{"/etc/passwd", "../x", ".codex/../../x", "a/./b", "a b", "a;b", "$HOME/x", ""} {
		b := Bundle{Files: []File{{Path: p, Body: "x"}}}
		if err := b.Validate(); err == nil {
			t.Errorf("%q was accepted", p)
		}
		b = Bundle{Files: []File{{Path: ".ok", WindowsPath: p, Body: "x"}}}
		if p != "" && b.Validate() == nil {
			t.Errorf("windows path %q was accepted", p)
		}
	}
	if err := (Bundle{Files: []File{{Path: ".config/crush/crush.json", WindowsPath: "AppData/Local/crush/crush.json", Body: "x"}}}).Validate(); err != nil {
		t.Errorf("a real bundle was refused: %v", err)
	}
}

// The shell script, run for real against a scratch home: it writes every file
// byte for byte, sources the env file from the profile once, and on a second
// run keeps what it replaces.
func TestShellScriptWritesTheFiles(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, ".bashrc"), []byte("# mine\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Quotes, dollars, backticks and a line that looks like a terminator:
	// none of it may be read by the shell.
	tricky := "a = '$HOME' \"`x`\"\nCLAUDICATION_EOF\n\\n end"
	env := "export ANTHROPIC_AUTH_TOKEN=clc_x\nclaude() {\n  command claude \"$@\"\n}\n"
	b := Bundle{Key: "laptop", Files: []File{
		{Client: "Codex", Path: ".codex/config.toml", Body: tricky},
		{Client: "Claude Code", Path: ".config/claudication/claude-code.sh", Env: true, Body: env},
	}}

	run := func() {
		t.Helper()
		cmd := exec.Command(sh)
		cmd.Stdin = strings.NewReader(Shell(b))
		cmd.Env = []string{"HOME=" + home, "PATH=" + os.Getenv("PATH")}
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("script failed: %v\n%s", err, out)
		}
	}
	run()
	got, err := os.ReadFile(filepath.Join(home, ".codex/config.toml"))
	if err != nil || string(got) != tricky+"\n" {
		t.Errorf("config.toml = %q (%v)", got, err)
	}
	if got, _ := os.ReadFile(filepath.Join(home, ".config/claudication/claude-code.sh")); string(got) != env {
		t.Errorf("claude-code.sh = %q", got)
	}

	run()
	rc, _ := os.ReadFile(filepath.Join(home, ".bashrc"))
	if n := strings.Count(string(rc), "claude-code.sh\" ] && ."); n != 1 {
		t.Errorf("the profile sources the file %d times, want once:\n%s", n, rc)
	}
	if !strings.HasPrefix(string(rc), "# mine\n") {
		t.Error("the profile's own contents were not kept")
	}
	backups, _ := filepath.Glob(filepath.Join(home, ".codex/config.toml.bak.*"))
	if len(backups) != 1 {
		t.Errorf("backups after the second run: %v", backups)
	}
}

// The PowerShell script carries files base64-encoded and sets an env file's
// variables for the user, quoted so nothing in them is read as PowerShell.
func TestPowerShellScript(t *testing.T) {
	b := Bundle{Key: "o'brien", Files: []File{
		{Client: "crush", Path: ".config/crush/crush.json", WindowsPath: "AppData/Local/crush/crush.json", Body: `{"$x": "y"}`},
		{Client: "Claude Code", Path: ".config/claudication/claude-code.sh", Env: true,
			Body: "export ANTHROPIC_BASE_URL=https://gw\nexport ANTHROPIC_MODEL='claude-large'\nclaude() {\n}\n"},
	}}
	ps := PowerShell(b)
	for _, want := range []string{
		`Put-ClaudicationFile 'AppData\Local\crush\crush.json' 'eyIkeCI6ICJ5In0='`,
		`[Environment]::SetEnvironmentVariable('ANTHROPIC_BASE_URL', 'https://gw', 'User')`,
		`[Environment]::SetEnvironmentVariable('ANTHROPIC_MODEL', 'claude-large', 'User')`,
		`'o''brien'`,
	} {
		if !strings.Contains(ps, want) {
			t.Errorf("missing %s in:\n%s", want, ps)
		}
	}
	if strings.Contains(ps, "claude()") {
		t.Error("a shell function leaked into the PowerShell script")
	}
}

// A registry file writes REG_SZ values under the machine-policy key on
// Windows, in a settled order, elevating when it is not already; and it does
// nothing but say the client is Windows-only elsewhere.
func TestRegistryFile(t *testing.T) {
	b := Bundle{Key: "desktop", Files: []File{{
		Client:   "Claude desktop app",
		Registry: &Registry{Hive: "HKLM", Key: `SOFTWARE\Policies\Claude`},
		Body:     `{"inferenceProvider":"gateway","inferenceGatewayBaseUrl":"https://gw","inferenceGatewayApiKey":"clc_x"}`,
	}}}
	if err := b.Validate(); err != nil {
		t.Fatalf("a registry bundle was refused: %v", err)
	}
	ps := PowerShell(b)
	for _, want := range []string{
		`$k = 'HKLM:\SOFTWARE\Policies\Claude'`,
		"New-Item -Path $k -Force | Out-Null",
		`Set-ItemProperty -Path $k -Name 'inferenceGatewayApiKey' -Value 'clc_x' -Type String`,
		`Set-ItemProperty -Path $k -Name 'inferenceGatewayBaseUrl' -Value 'https://gw' -Type String`,
		`Set-ItemProperty -Path $k -Name 'inferenceProvider' -Value 'gateway' -Type String`,
		// Writes the Policies subtree, so it runs elevated: straight through
		// when it already is, in an elevated child otherwise.
		"IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)",
		"Start-Process powershell -Verb RunAs",
	} {
		if !strings.Contains(ps, want) {
			t.Errorf("missing %s in:\n%s", want, ps)
		}
	}
	// In settled order, so the script is the same every time it is made.
	if i, j := strings.Index(ps, "inferenceGatewayApiKey"), strings.Index(ps, "inferenceProvider"); i > j {
		t.Error("registry values are not written in a settled order")
	}
	// No variables, so no "open a new terminal" tail.
	if strings.Contains(ps, "Open a new terminal") {
		t.Error("a registry-only script tells the user to open a terminal")
	}
	sh := Shell(b)
	if !strings.Contains(sh, "Windows only") {
		t.Errorf("the sh script does not say the client is Windows-only:\n%s", sh)
	}
	if strings.Contains(sh, "Set-ItemProperty") || strings.Contains(sh, "put \"") {
		t.Error("the sh script tries to write the registry file")
	}
}

// A registry file names a hive and a key, no path, and holds a readable flat
// object; anything else is refused before a link is made.
func TestRegistryFileValidated(t *testing.T) {
	ok := `{"a":"b"}`
	k := `SOFTWARE\Claude`
	for name, f := range map[string]File{
		"no hive":        {Registry: &Registry{Key: k}, Body: ok},
		"bad hive":       {Registry: &Registry{Hive: "HKX", Key: k}, Body: ok},
		"bad key":        {Registry: &Registry{Hive: "HKLM", Key: "../etc"}, Body: ok},
		"a path too":     {Registry: &Registry{Hive: "HKLM", Key: k}, Path: ".x", Body: ok},
		"a windows path": {Registry: &Registry{Hive: "HKLM", Key: k}, WindowsPath: "x", Body: ok},
		"merged":         {Registry: &Registry{Hive: "HKLM", Key: k}, Merge: &Merge{Format: "json"}, Body: ok},
		"not an object":  {Registry: &Registry{Hive: "HKLM", Key: k}, Body: `["a"]`},
		"not strings":    {Registry: &Registry{Hive: "HKLM", Key: k}, Body: `{"a":1}`},
		"empty":          {Registry: &Registry{Hive: "HKLM", Key: k}, Body: `{}`},
		"odd name":       {Registry: &Registry{Hive: "HKLM", Key: k}, Body: `{"a b":"c"}`},
	} {
		if err := (Bundle{Files: []File{f}}).Validate(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	good := File{Registry: &Registry{Hive: "HKCU", Key: `SOFTWARE\Policies\Claude`}, Body: ok}
	if err := (Bundle{Files: []File{good}}).Validate(); err != nil {
		t.Errorf("a good registry file was refused: %v", err)
	}
}

// A code is eight symbols, dashed in the middle, read however it was typed.
func TestCodeAsTyped(t *testing.T) {
	for i := 0; i < 200; i++ {
		c, err := newCode()
		if err != nil {
			t.Fatal(err)
		}
		if len(c) != 9 || c[4] != '-' || Code(c) != c {
			t.Fatalf("code %q does not read back as itself", c)
		}
	}
	for typed, want := range map[string]string{
		"K7M4-QX9P":   "K7M4-QX9P",
		"k7m4qx9p":    "K7M4-QX9P",
		" k7m4 qx9p ": "K7M4-QX9P",
		"O1IL-0000":   "0111-0000",
		"K7M4-QX9":    "",
		"K7M4-QX9PZ":  "",
		"K7M4-QX9U":   "",
		"K7M4/QX9P":   "",
		"":            "",
	} {
		if got := Code(typed); got != want {
			t.Errorf("Code(%q) = %q, want %q", typed, got, want)
		}
	}
}

// The command is short and unquoted for an ordinary address, and quoted for
// one a shell would read as more than a word.
func TestCommandIsShort(t *testing.T) {
	if got := Command("https://gw.example:8443/prefix", "K7M4-QX9P", false); got != "curl -sL https://gw.example:8443/prefix/i/K7M4-QX9P | sh" {
		t.Errorf("sh: %s", got)
	}
	if got := Command("https://gw.example", "K7M4-QX9P", true); got != "irm https://gw.example/i/K7M4-QX9P | iex" {
		t.Errorf("ps1: %s", got)
	}
	if got := Command("https://gw.example/a b", "K7M4-QX9P", false); got != "curl -sL 'https://gw.example/a b/i/K7M4-QX9P' | sh" {
		t.Errorf("an address with a space: %s", got)
	}
}

// The line with no code is the same for every link, and its script is
// valid sh that fetches from the address it was given, quoted.
func TestPrompt(t *testing.T) {
	if got := PromptCommand("https://gw.example", false); got != "curl -sL https://gw.example/i | sh" {
		t.Errorf("sh prompt: %s", got)
	}
	if got := PromptCommand("https://gw.example", true); got != "irm https://gw.example/i | iex" {
		t.Errorf("ps1 prompt: %s", got)
	}
	script := Prompt("https://gw.example:8443", false)
	if !strings.Contains(script, `url='https://gw.example:8443/i/'"$code?shell=sh"`) || !strings.Contains(script, "</dev/tty") {
		t.Errorf("sh:\n%s", script)
	}
	// wget discards the body on an error status, so the fallback must notice
	// the failure and say so rather than pipe nothing into sh and do nothing.
	if !strings.Contains(script, `elif body=$(wget -qO- "$url"); then`) || !strings.Contains(script, "could not fetch the setup script") {
		t.Errorf("sh wget fallback does not handle failure:\n%s", script)
	}
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	cmd := exec.Command(sh, "-n")
	cmd.Stdin = strings.NewReader(script)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Errorf("sh -n: %v\n%s", err, out)
	}
	if ps := Prompt("https://gw.example", true); !strings.Contains(ps, "Invoke-RestMethod ('https://gw.example/i/' + $code + '?shell=ps1')") {
		t.Errorf("ps1:\n%s", ps)
	}
}
