// Package browsergate holds the browser tool-surface capability gate and machine refusal diagnostics for the ego
// built-in browser program.
//
//persona:layer library
package browsergate

import (
	"fmt"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/devicecontrol"
	"github.com/nwverse/persona/server/internal/proto"
)

// CapabilitySupported reports whether goos passes the browser platform capability gate for a node with hasCapability.
// It reuses devicecontrol.SupportsOS, so Windows requires nodeproto.BrowserWindowsEgoV1 while macOS and Linux pass.
func CapabilitySupported(goos string, hasCapability func(string) bool) bool {
	return devicecontrol.SupportsOS(goos, hasCapability)
}

// Available reports whether at least one configured machine can serve programID on the browser tool surface.
// lookup returns a machine's node.info, whether it is a modern node, and whether its record is loaded. A missing
// machine record or unreported OS is capability-unknown and preserves the surface. A machine on a platform the
// manifest does not support is ignored; a supported-platform machine must also pass CapabilitySupported (an outdated
// Windows node without BrowserWindowsEgoV1 is skipped). A node advertising programID or a legacy node with an empty
// program list keeps availability; a modern node with an empty list or a list omitting programID is trimmed.
func Available(programID string, configured []string, lookup func(id string) (info proto.NodeInfo, modern, present bool), supportsOS func(string) bool) bool {
	for _, id := range configured {
		info, modern, present := lookup(id)
		if !present {
			return true
		}
		if info.OS == "" {
			return true
		}
		if !supportsOS(info.OS) {
			continue
		}
		if !CapabilitySupported(info.OS, func(capability string) bool { return slices.Contains(info.Capabilities, capability) }) {
			continue
		}
		if len(info.BuiltinPrograms) == 0 {
			if !modern {
				return true
			}
			continue
		}
		if slices.Contains(info.BuiltinPrograms, programID) {
			return true
		}
	}
	return false
}

// MachineRefusal explains why a named machine cannot serve browser_* tools. An outdated Windows node without
// BrowserWindowsEgoV1 needs a Persona Link update; platforms whose browser status is not projected into machine
// pages point to the Browser (ego) extension settings; macOS and Linux keep the machine-page guidance.
func MachineRefusal(goos, machineID, ids string, hasCapability func(string) bool) error {
	if strings.EqualFold(strings.TrimSpace(goos), "windows") && !CapabilitySupported(goos, hasCapability) {
		return fmt.Errorf("the browser on %s is unavailable: Persona Link on that Windows computer needs an update to support Windows ego lite", machineID)
	}
	if !devicecontrol.ProjectBrowserInMachineExtras(goos) {
		return fmt.Errorf("the browser on %s is not turned on (on for: %s); the user turns it on in the Browser (ego) extension settings in the app", machineID, ids)
	}
	return fmt.Errorf("the browser on %s is not turned on (on for: %s); the user turns it on on the machine's page in the app", machineID, ids)
}
