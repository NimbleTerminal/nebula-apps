module nimbleterminal.dev/nebula-apps/drivers/ds4go

go 1.27.4

toolchain go1.27.5

require (
	charm.land/fantasy v0.48.5
	nimbleterminal.dev/nebula-apps v0.0.0
)

require (
	charm.land/bubbles/v2 v2.2.2 // indirect
	charm.land/bubbletea/v2 v2.4.1 // indirect
	charm.land/lipgloss/v2 v2.1.1 // indirect
	github.com/NimbleMarkets/oksvg v0.1.7 // indirect
	github.com/bits-and-blooms/bitset v1.30.0 // indirect
	github.com/charmbracelet/colorprofile v0.4.3 // indirect
	github.com/charmbracelet/openai-go v0.0.0-20260921175203-216db9e71b83 // indirect
	github.com/charmbracelet/ultraviolet v0.0.0-20261216112014-4a8c41abade1 // indirect
	github.com/charmbracelet/x/ansi v0.12.1 // indirect
	github.com/charmbracelet/x/exp/slice v0.1.0 // indirect
	github.com/charmbracelet/x/term v0.2.2 // indirect
	github.com/charmbracelet/x/termios v0.1.1 // indirect
	github.com/charmbracelet/x/windows v0.2.2 // indirect
	github.com/clipperhouse/displaywidth v0.11.0 // indirect
	github.com/clipperhouse/uax29/v2 v2.7.0 // indirect
	github.com/coder/websocket v1.8.15 // indirect
	github.com/go-viper/mapstructure/v2 v2.5.0 // indirect
	github.com/goccy/go-yaml v1.19.2 // indirect
	github.com/google/uuid v1.6.0 // indirect
	github.com/kaptinlin/jsonpointer v0.4.28 // indirect
	github.com/kaptinlin/jsonschema v0.9.10 // indirect
	github.com/lucasb-eyer/go-colorful v1.4.1 // indirect
	github.com/mattn/go-runewidth v0.0.33 // indirect
	github.com/molecule-man/go-brrr v1.3.1 // indirect
	github.com/muesli/cancelreader v0.2.2 // indirect
	github.com/rivo/uniseg v0.4.8-0.20261110175422-3a370411ca06 // indirect
	github.com/srwiley/rasterx v0.0.0-20261128054241-78f2104be592 // indirect
	github.com/tidwall/gjson v1.20.6 // indirect
	github.com/tidwall/match v1.1.1 // indirect
	github.com/tidwall/pretty v1.3.0 // indirect
	github.com/tidwall/sjson v1.2.5 // indirect
	github.com/xo/terminfo v1.3.1 // indirect
	github.com/yosida95/uritemplate/v3 v3.0.2 // indirect
	golang.org/x/image v0.49.0 // indirect
	golang.org/x/net v0.65.0 // indirect
	golang.org/x/sync v0.25.0 // indirect
	golang.org/x/sys v0.51.0 // indirect
	golang.org/x/text v0.45.0 // indirect
	nimbleterminal.dev/ntconfine v0.4.0 // indirect
	nimbleterminal.dev/ntconfine/pkg/confine v0.4.1-0.20261215032301-16898ad98e11 // indirect
	nimbleterminal.dev/ntmediabox v0.4.0 // indirect
	nimbleterminal.dev/ntmediabox/pkg/mediabox v0.4.0 // indirect
	nimbleterminal.dev/ntpicture v0.3.2-0.20261213232530-5f25c959b63e // indirect
	nimbleterminal.dev/ntsvg v0.7.0 // indirect
)

replace nimbleterminal.dev/nebula-apps => ../..

replace github.com/srwiley/rasterx => github.com/neomantra/rasterx v0.1.1

replace nimbleterminal.dev/nebula => ../../../nebula

// Temporary upstream fixes required by nt3d v0.16.1 (same pins as ../nebula).
replace github.com/gogpu/wgpu => github.com/neomantra/wgpu v0.0.0-20261213223344-84bcc0aa131c

replace github.com/charmbracelet/ultraviolet => github.com/neomantra/ultraviolet v0.0.0-20261214174418-9b407e825b29
