package browsergate_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/builtinext"
	"github.com/nwverse/persona/server/internal/devicecontrol"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/extmgr/browsergate"
	"github.com/nwverse/persona/server/internal/moduleswitch"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
)

type testFacts struct {
	info    proto.NodeInfo
	modern  bool
	present bool
}

func machine(id, goos string, windowsCap bool, programs []string, modern bool) testFacts {
	info := proto.NodeInfo{OS: goos, BuiltinPrograms: programs}
	if windowsCap {
		info.Capabilities = []string{nodeproto.BrowserWindowsEgoV1}
	}
	if modern {
		info.BuiltinHandoffs = []string{"imessage"}
	}
	return testFacts{info: info, modern: modern, present: true}
}

func lookupOf(machines map[string]testFacts) func(string) (proto.NodeInfo, bool, bool) {
	return func(id string) (proto.NodeInfo, bool, bool) {
		if m, ok := machines[id]; ok {
			return m.info, m.modern, m.present
		}
		return proto.NodeInfo{}, false, false
	}
}

func egoSupportedOS(goos string) bool {
	return slices.Contains([]string{"darwin", "linux", "windows"}, goos)
}

func cuaSupportedOS(goos string) bool {
	return goos == "darwin"
}

func TestAvailableLegacyWindowsWithoutCapabilityIsHidden(t *testing.T) {
	for _, modern := range []bool{false, true} {
		machines := map[string]testFacts{
			"win-old": machine("win-old", "windows", false, []string{"ego"}, modern),
		}
		if browsergate.Available("ego", []string{"win-old"}, lookupOf(machines), egoSupportedOS) {
			t.Fatalf("legacy Windows node (modern=%v) without %s must not keep browser tools", modern, nodeproto.BrowserWindowsEgoV1)
		}
	}
}

func TestAvailableCapableWindowsExposesBrowserTools(t *testing.T) {
	for _, tc := range []struct {
		name     string
		programs []string
		modern   bool
		want     bool
	}{
		{"advertises ego", []string{"ego"}, true, true},
		{"legacy empty list", nil, false, true},
		{"modern empty list is trimmed", nil, true, false},
		{"modern trimmed list omits ego", []string{"imessage"}, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			machines := map[string]testFacts{
				"win-cap": machine("win-cap", "windows", true, tc.programs, tc.modern),
			}
			if got := browsergate.Available("ego", []string{"win-cap"}, lookupOf(machines), egoSupportedOS); got != tc.want {
				t.Fatalf("Available(capable Windows) = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestAvailableMixedAndUnknownMachinesPreserveTools(t *testing.T) {
	legacyWin := machine("win-old", "windows", false, []string{"ego"}, true)
	for _, tc := range []struct {
		name       string
		others     map[string]testFacts
		configured []string
	}{
		{"capable Mac", map[string]testFacts{"mac": machine("mac", "darwin", false, []string{"ego"}, true)}, []string{"win-old", "mac"}},
		{"capable Linux", map[string]testFacts{"linux": machine("linux", "linux", false, []string{"ego"}, true)}, []string{"win-old", "linux"}},
		{"capable Windows", map[string]testFacts{"win-cap": machine("win-cap", "windows", true, []string{"ego"}, true)}, []string{"win-old", "win-cap"}},
		{"unreported OS", map[string]testFacts{"restarting": {present: true}}, []string{"win-old", "restarting"}},
		{"missing machine record", nil, []string{"win-old", "not-loaded"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			machines := map[string]testFacts{"win-old": legacyWin}
			for id, m := range tc.others {
				machines[id] = m
			}
			if !browsergate.Available("ego", tc.configured, lookupOf(machines), egoSupportedOS) {
				t.Fatal("mixed configuration must preserve browser tools")
			}
		})
	}
}

func TestMachineRefusalDiagnostics(t *testing.T) {
	legacy := browsergate.MachineRefusal("windows", "win-old", "win-old", func(string) bool { return false })
	if legacy == nil || !strings.Contains(legacy.Error(), "Persona Link") || !strings.Contains(legacy.Error(), "update") ||
		!strings.Contains(legacy.Error(), "Windows ego lite") || strings.Contains(legacy.Error(), "machine's page") {
		t.Fatalf("legacy Windows refusal = %v", legacy)
	}
	capable := func(capability string) bool { return capability == nodeproto.BrowserWindowsEgoV1 }
	winDisabled := browsergate.MachineRefusal("windows", "win-cap", "mac", capable)
	if winDisabled == nil || !strings.Contains(winDisabled.Error(), "Browser (ego) extension settings") ||
		strings.Contains(winDisabled.Error(), "machine's page") {
		t.Fatalf("capable Windows refusal = %v", winDisabled)
	}
	for _, id := range []string{"mac", "linux"} {
		got := browsergate.MachineRefusal(map[string]string{"mac": "darwin", "linux": "linux"}[id], id, "none", capable)
		want := fmt.Sprintf("the browser on %s is not turned on (on for: none); the user turns it on on the machine's page in the app", id)
		if got == nil || got.Error() != want {
			t.Fatalf("%s refusal = %v, want %q", id, got, want)
		}
	}
	other := browsergate.MachineRefusal("freebsd", "bsd", "none", capable)
	if other == nil || !strings.Contains(other.Error(), "Browser (ego) extension settings") {
		t.Fatalf("unsupported platform refusal = %v", other)
	}
}

type generatedMachine struct {
	id         string
	goos       string
	windowsCap bool
	programs   []string
	modern     bool
	configured bool
}

func expectedAvailable(programID string, machines []generatedMachine, supportsOS func(string) bool, requireWindowsCap bool) bool {
	for _, g := range machines {
		if !g.configured {
			continue
		}
		if g.goos == "" {
			return true
		}
		if !supportsOS(g.goos) {
			continue
		}
		if requireWindowsCap && g.goos == "windows" && !g.windowsCap {
			continue
		}
		if len(g.programs) == 0 {
			if !g.modern {
				return true
			}
			continue
		}
		if slices.Contains(g.programs, programID) {
			return true
		}
	}
	return false
}

func onlyLegacyWindowsConfigured(machines []generatedMachine) bool {
	saw := false
	for _, g := range machines {
		if !g.configured {
			continue
		}
		saw = true
		if !strings.EqualFold(strings.TrimSpace(g.goos), "windows") || g.windowsCap {
			return false
		}
	}
	return saw
}

func TestAvailableProperty(t *testing.T) {
	osChoices := []string{"", "darwin", "linux", "windows", "freebsd", "Windows"}
	programChoices := [][]string{nil, {}, {"ego"}, {"cua"}, {"imessage"}, {"ego", "cua"}, {"other"}}
	rapid.Check(t, func(rt *rapid.T) {
		count := rapid.IntRange(0, 4).Draw(rt, "machine_count")
		machines := make([]generatedMachine, 0, count)
		facts := map[string]testFacts{}
		configured := []string{}
		for i := range count {
			g := generatedMachine{
				id:         fmt.Sprintf("m%d", i),
				goos:       osChoices[rapid.IntRange(0, len(osChoices)-1).Draw(rt, fmt.Sprintf("os_%d", i))],
				windowsCap: rapid.Bool().Draw(rt, fmt.Sprintf("windows_cap_%d", i)),
				programs:   slices.Clone(programChoices[rapid.IntRange(0, len(programChoices)-1).Draw(rt, fmt.Sprintf("programs_%d", i))]),
				modern:     rapid.Bool().Draw(rt, fmt.Sprintf("modern_%d", i)),
				configured: rapid.Bool().Draw(rt, fmt.Sprintf("configured_%d", i)),
			}
			machines = append(machines, g)
			facts[g.id] = machine(g.id, g.goos, g.windowsCap, g.programs, g.modern)
			if g.configured {
				configured = append(configured, g.id)
			}
		}
		wantBrowser := expectedAvailable("ego", machines, egoSupportedOS, true)
		if got := browsergate.Available("ego", configured, lookupOf(facts), egoSupportedOS); got != wantBrowser {
			rt.Fatalf("machines=%+v: browser Available=%v, want %v", machines, got, wantBrowser)
		}
		if onlyLegacyWindowsConfigured(machines) && browsergate.Available("ego", configured, lookupOf(facts), egoSupportedOS) {
			rt.Fatalf("machines=%+v: legacy Windows machines without %s kept browser tools", machines, nodeproto.BrowserWindowsEgoV1)
		}
		wantComputer := expectedAvailable("cua", machines, cuaSupportedOS, false)
		if got := browsergate.Available("cua", configured, lookupOf(facts), cuaSupportedOS); got != wantComputer {
			rt.Fatalf("machines=%+v: computer Available=%v, want %v", machines, got, wantComputer)
		}
	})
}

func TestEgoManifestAndL10nCoverWindows(t *testing.T) {
	programs, err := filepath.Abs(filepath.Join("..", "..", "modules", "computer-use", "programs"))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(programs, "ego", "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	var manifest extension.Manifest
	if err := json.Unmarshal(raw, &manifest); err != nil {
		t.Fatalf("parse ego manifest: %v", err)
	}
	if !strings.Contains(strings.ToLower(manifest.Description), "windows") {
		t.Errorf("ego manifest description does not mention Windows: %q", manifest.Description)
	}
	schema, err := extension.ParseSchema(manifest.Configuration)
	if err != nil {
		t.Fatalf("parse ego schema: %v", err)
	}
	var osList []string
	machinesDesc := ""
	for _, f := range schema.Fields {
		if f.Name != "machines" {
			continue
		}
		machinesDesc = f.Description
		if f.Items != nil && len(f.Items.OS) > 0 {
			osList = f.Items.OS
		} else {
			osList = f.OS
		}
	}
	for _, goos := range []string{"darwin", "linux", "windows"} {
		if !slices.Contains(osList, goos) {
			t.Errorf("ego machines x-os = %v, missing %q", osList, goos)
		}
	}
	if !strings.Contains(strings.ToLower(machinesDesc), "windows") {
		t.Errorf("ego machines description does not mention Windows: %q", machinesDesc)
	}
	for _, lang := range []string{"zh-Hans", "ja"} {
		raw, err := os.ReadFile(filepath.Join(programs, "ego", "l10n", lang+".json"))
		if err != nil {
			t.Fatal(err)
		}
		text, err := extension.ParseTranslation(raw)
		if err != nil {
			t.Fatalf("parse ego %s l10n: %v", lang, err)
		}
		if !strings.Contains(strings.ToLower(text.Description), "windows") {
			t.Errorf("ego %s description does not mention Windows: %q", lang, text.Description)
		}
		machines := text.Configuration["machines"]
		if machines == nil || !strings.Contains(strings.ToLower(machines.Description), "windows") {
			t.Errorf("ego %s machines description does not mention Windows: %+v", lang, machines)
		}
		if len(text.Configuration) != len(schema.Fields) {
			t.Errorf("ego %s configuration fields = %d, want %d", lang, len(text.Configuration), len(schema.Fields))
		}
	}
}

// ---- external Manager integration tests through the exported AgentTools and CallTool surfaces ----

type gateStore struct {
	mu   sync.Mutex
	rows map[string]extension.Record
}

func newGateStore(configured []string) *gateStore {
	raw, _ := json.Marshal(map[string]any{"machines": configured})
	rows := map[string]extension.Record{}
	for _, id := range []string{"ego", "cua"} {
		rows[id] = extension.Record{ID: id, Source: extension.SourceBuiltin, Version: "0.0.1", Enabled: true, Config: raw}
	}
	return &gateStore{rows: rows}
}

func (s *gateStore) Setting(context.Context, string, any) (bool, error) { return false, nil }
func (s *gateStore) PutSetting(context.Context, string, any) error      { return nil }
func (s *gateStore) Extensions(context.Context) ([]extension.Record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]extension.Record, 0, len(s.rows))
	for _, r := range s.rows {
		out = append(out, r)
	}
	return out, nil
}
func (s *gateStore) PutExtension(_ context.Context, r extension.Record) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rows[r.ID] = r
	return nil
}
func (s *gateStore) DeleteExtension(_ context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.rows, id)
	return nil
}
func (s *gateStore) ExtensionSecrets(context.Context, string) (map[string]string, error) {
	return nil, nil
}
func (s *gateStore) PutExtensionSecret(context.Context, string, string, string) error { return nil }
func (s *gateStore) DeleteExtensionSecret(context.Context, string, string) error      { return nil }
func (s *gateStore) AddExtensionAudit(context.Context, string, string, string, json.RawMessage) error {
	return nil
}

type gateDevices struct {
	mu    sync.RWMutex
	views []devices.View
}

func (d *gateDevices) Has(id string) bool {
	d.mu.RLock()
	defer d.mu.RUnlock()
	for _, v := range d.views {
		if v.ID == id {
			return true
		}
	}
	return false
}
func (d *gateDevices) CallNode(context.Context, string, string, json.RawMessage) (json.RawMessage, error) {
	return nil, errors.New("node offline")
}
func (d *gateDevices) Views() []devices.View {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return slices.Clone(d.views)
}

type gateMachine struct {
	id     string
	info   proto.NodeInfo
	online bool
}

func startGateManager(t *testing.T, configured []string, machines []gateMachine) *extmgr.Manager {
	t.Helper()
	dir, err := filepath.Abs(filepath.Join("..", "..", "modules", "computer-use", "programs"))
	if err != nil {
		t.Fatal(err)
	}
	builtinext.RegisterBuiltinProgramModule("ego", "computer-use")
	builtinext.RegisterBuiltinProgramModule("cua", "computer-use")
	builtinext.RegisterBuiltinProgramModulePresent("computer-use", os.DirFS(dir))
	fakeDevices := &gateDevices{}
	for _, g := range machines {
		fakeDevices.views = append(fakeDevices.views, devices.View{
			Summary: devices.Summary{ID: g.id, Name: g.id, Online: g.online, Reachable: g.online},
			Info:    g.info,
		})
	}
	manager := extmgr.New(extmgr.Options{
		Dir:     t.TempDir(),
		Config:  &extmgr.Config{},
		Store:   newGateStore(configured),
		Devices: fakeDevices,
		Modules: moduleswitch.Set{},
		Logf:    func(string, ...any) {},
	})
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = manager.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	select {
	case <-manager.Started():
	case <-time.After(30 * time.Second):
		t.Fatal("manager did not start")
	}
	return manager
}

func assistantBrowserTools(manager *extmgr.Manager) bool {
	_, assistantOnly := manager.AgentTools(context.Background(), true)
	found := map[string]bool{}
	for _, tool := range assistantOnly {
		found[tool.Name] = true
	}
	return found["browser_run"] && found["browser_look"] && found["browser_fetch_download"]
}

func TestManagerBrowserToolsAndRefusalForWindows(t *testing.T) {
	legacyWin := gateMachine{id: "win-old", online: true, info: proto.NodeInfo{OS: "windows", BuiltinPrograms: []string{"ego"}}}
	capWin := gateMachine{
		id: "win-cap", online: true,
		info: proto.NodeInfo{
			OS:              "windows",
			Capabilities:    []string{nodeproto.BrowserWindowsEgoV1},
			BuiltinPrograms: []string{"ego"},
			BuiltinHandoffs: []string{"imessage"},
		},
	}
	capWinOff := gateMachine{
		id: "win-cap-off", online: true,
		info: proto.NodeInfo{
			OS:              "windows",
			Capabilities:    []string{nodeproto.BrowserWindowsEgoV1},
			BuiltinPrograms: []string{"ego"},
			BuiltinHandoffs: []string{"imessage"},
		},
	}
	mac := gateMachine{id: "mac", online: true, info: proto.NodeInfo{OS: "darwin", BuiltinPrograms: []string{"ego"}}}
	if devicecontrol.ProjectBrowserInMachineExtras("windows") {
		t.Fatal("ProjectBrowserInMachineExtras(windows) must stay false")
	}

	t.Run("legacy windows only hides tools and explains update", func(t *testing.T) {
		manager := startGateManager(t, []string{"win-old"}, []gateMachine{legacyWin})
		if assistantBrowserTools(manager) {
			t.Fatal("legacy Windows node must hide browser tools")
		}
		res, handled := manager.CallTool(context.Background(), "caller", "sess", "browser_run",
			json.RawMessage(`{"machine":"win-old","script":"return 1"}`), true)
		if !handled || !res.IsError || len(res.Content) == 0 {
			t.Fatalf("browser_run on legacy Windows = handled:%v %+v", handled, res)
		}
		msg := res.Content[0].Text
		if !strings.Contains(msg, "Persona Link") || !strings.Contains(msg, "update") || !strings.Contains(msg, "Windows ego lite") ||
			strings.Contains(msg, "machine's page") {
			t.Fatalf("legacy Windows refusal = %q", msg)
		}
	})

	t.Run("capable windows exposes tools and disabled guidance points to extension settings", func(t *testing.T) {
		manager := startGateManager(t, []string{"win-cap"}, []gateMachine{capWin, capWinOff})
		if !assistantBrowserTools(manager) {
			t.Fatal("capable Windows node must expose browser tools")
		}
		res, handled := manager.CallTool(context.Background(), "caller", "sess", "browser_run",
			json.RawMessage(`{"machine":"win-cap-off","script":"return 1"}`), true)
		if !handled || !res.IsError || len(res.Content) == 0 {
			t.Fatalf("browser_run on disabled Windows = handled:%v %+v", handled, res)
		}
		msg := res.Content[0].Text
		if !strings.Contains(msg, "Browser (ego) extension settings") || strings.Contains(msg, "machine's page") {
			t.Fatalf("disabled Windows refusal = %q", msg)
		}
	})

	t.Run("legacy windows plus capable Mac preserves tools", func(t *testing.T) {
		manager := startGateManager(t, []string{"win-old", "mac"}, []gateMachine{legacyWin, mac})
		if !assistantBrowserTools(manager) {
			t.Fatal("mixed legacy Windows plus capable Mac must preserve browser tools")
		}
	})
}
