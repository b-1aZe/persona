package launchers

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude"
)

func TestClaudeSettingsRPCLocale(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	home := launchKeyHome(t)
	f := start(t, home)
	settingsPath := claude.ResolveSettingsFile(filepath.Join(home, ".claude"))

	wantSettings := func(t *testing.T, lang i18n.Lang) []node.ClaudeSetting {
		t.Helper()
		b, err := os.ReadFile(settingsPath)
		if err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		views, err := claude.SettingViews(b, lang)
		if err != nil {
			t.Fatal(err)
		}
		raw := make([]node.ClaudeSetting, len(views))
		for i, v := range views {
			raw[i] = node.ClaudeSetting{
				Key: v.Key(), Title: v.Title(), Detail: v.Detail(), Type: v.Type(),
				Options: v.Options(), Default: v.Default(), Value: v.Value(), IgnoredValue: v.IgnoredValue(),
			}
		}
		encoded, err := json.Marshal(raw)
		if err != nil {
			t.Fatal(err)
		}
		var out []node.ClaudeSetting
		if err := json.Unmarshal(encoded, &out); err != nil {
			t.Fatal(err)
		}
		return out
	}

	for _, method := range []string{"claude.settings", "claude.settings.set"} {
		for _, tc := range []struct {
			locale string
			want   i18n.Lang
		}{
			{"en-US", i18n.En}, {"zh-TW", i18n.ZhHans}, {"ja-JP", i18n.Ja},
			{"de", i18n.En}, {"", i18n.Default},
		} {
			t.Run(method+"/"+tc.locale, func(t *testing.T) {
				params := map[string]any{"key": "effortLevel", "value": "high"}
				if tc.locale != "" {
					params["locale"] = tc.locale
				}
				var out struct {
					Settings []node.ClaudeSetting `json:"settings"`
				}
				f.call(method, params, &out)
				want := wantSettings(t, tc.want)
				if !reflect.DeepEqual(out.Settings, want) {
					t.Fatalf("settings = %+v, want response in %s: %+v", out.Settings, tc.want, want)
				}
				if method == "claude.settings.set" {
					for _, setting := range out.Settings {
						if setting.Key == "effortLevel" && setting.Value != "high" {
							t.Fatalf("save did not apply: %+v", setting)
						}
					}
				}
			})
		}
	}
}
