package caddoc

import (
	"crypto/sha256"
	"fmt"
	"strings"
)

// ProceduralLua deterministically synthesizes a rich, valid Lua CAD assembly
// from prompt for instant offline (--no-engine / mock) execution and demos.
func ProceduralLua(prompt string) string {
	lower := strings.ToLower(strings.TrimSpace(prompt))
	sum := sha256.Sum256([]byte(lower))
	seed := int(sum[0])

	switch {
	case strings.Contains(lower, "gear") || strings.Contains(lower, "wheel") || strings.Contains(lower, "sprocket") || strings.Contains(lower, "pulley"):
		teeth := 10 + (seed % 6)
		return fmt.Sprintf(`local sdf = require("sdf")

-- Parametric %d-tooth flanged spur gear ("`+"%s"+`")
local outer_r = 14.0
local thick = 5.0
local body = sdf.cylinder(outer_r - 1.6, thick, 0.35)

for i = 0, %d - 1 do
  local a = (i / %d) * 2.0 * math.pi
  local tooth = sdf.box(3.4, 2.3, thick, 0.25)
    :rotate_z(a)
    :translate(math.cos(a) * (outer_r - 1.1), math.sin(a) * (outer_r - 1.1), 0)
  body = body:k(0.35):union(tooth)
end

local hub = sdf.cylinder(6.2, thick + 3.2, 0.4)
body = body:k(0.6):union(hub)

-- Lightening pockets + keyway bore
for i = 0, 5 do
  local a = (i / 6.0) * 2.0 * math.pi
  local pocket = sdf.cylinder(2.0, thick + 4.0, 0)
    :translate(math.cos(a) * 9.2, math.sin(a) * 9.2, 0)
  body = body:diff(pocket)
end

local bore = sdf.cylinder(3.0, thick + 8.0, 0)
local keyway = sdf.box(2.0, 1.6, thick + 8.0, 0):translate(3.0, 0, 0)
body = body:diff(bore:union(keyway))

sdf.register("spur_gear", body, "#38bdf8")
`, teeth, sanitizeLuaComment(prompt), teeth, teeth)

	case strings.Contains(lower, "enclosure") || strings.Contains(lower, "case") || strings.Contains(lower, "housing") || strings.Contains(lower, "box"):
		return fmt.Sprintf(`local sdf = require("sdf")

-- Vented sensor enclosure with corner standoffs ("`+"%s"+`")
local outer = sdf.box(32, 22, 12, 1.6)
local cavity = sdf.box(28.4, 18.4, 11.0, 0.8):translate(0, 0, 1.8)
local shell = outer:diff(cavity)

-- Side ventilation slots
for i = -2, 2 do
  local slot = sdf.box(1.4, 26, 6.0, 0.3):translate(i * 3.4, 0, 1.2)
  shell = shell:diff(slot)
end

-- Four M3 PCB mounting bosses
local bosses = nil
local coords = { {-11.5, -6.8}, {11.5, -6.8}, {-11.5, 6.8}, {11.5, 6.8} }
for _, c in ipairs(coords) do
  local post = sdf.cylinder(2.1, 6.5, 0.2)
    :diff(sdf.cylinder(1.1, 8.0, 0))
    :translate(c[1], c[2], -2.2)
  if bosses == nil then bosses = post else bosses = bosses:union(post) end
end

sdf.register("enclosure_shell", shell, "#38bdf8")
sdf.register("pcb_standoffs", bosses, "#f59e0b")
`, sanitizeLuaComment(prompt))

	case strings.Contains(lower, "rocket") || strings.Contains(lower, "tower") || strings.Contains(lower, "lander") || strings.Contains(lower, "turret"):
		return fmt.Sprintf(`local sdf = require("sdf")

-- Orbital lander module ("`+"%s"+`")
local hull = sdf.cylinder(6.5, 16.0, 1.2)
  :k(1.4):union(sdf.sphere(6.2):translate(0, 0, 8.0))
local nozzle = sdf.cylinder(3.4, 4.5, 0.3):shell(0.55):translate(0, 0, -9.2)

local fins = nil
for i = 0, 3 do
  local a = (i / 4.0) * 2.0 * math.pi
  local fin = sdf.box(5.5, 1.1, 8.5, 0.25)
    :translate(7.4, 0, -4.5)
    :rotate_z(a)
  if fins == nil then fins = fin else fins = fins:union(fin) end
end

local porthole = sdf.cylinder(2.0, 6.0, 0.2):rotate_y(math.pi / 2):translate(5.2, 0, 3.5)
hull = hull:diff(porthole)

sdf.register("lander_hull", hull:union(nozzle), "#7dd3fc")
sdf.register("landing_fins", fins, "#fb923c")
`, sanitizeLuaComment(prompt))

	default:
		// Signature flanged precision mounting bracket with gusset & counterbored holes.
		w := 26.0 + float64(seed%5)*2.0
		d := 18.0 + float64((seed/5)%4)*2.0
		return fmt.Sprintf(`local sdf = require("sdf")

-- Precision flanged CAD mounting bracket ("`+"%s"+`")
local base = sdf.box(%.1f, %.1f, 3.6, 0.6):translate(0, 0, -5.2)
local wall = sdf.box(4.0, %.1f, 14.0, 0.6):translate(-%.1f, 0, 0.8)
local gusset = sdf.triprism(9.0, 3.0)
  :rotate_x(math.pi / 2)
  :translate(-%.1f, 0, -1.2)

local bracket = base:k(1.1):union(wall):k(0.8):union(gusset)

-- Counterbored mounting holes on base plate
for _, y in ipairs({ -%.1f, %.1f }) do
  local hole = sdf.cylinder(2.1, 10.0, 0):translate(4.5, y, -5.2)
  local cbore = sdf.cylinder(3.6, 3.0, 0):translate(4.5, y, -3.6)
  bracket = bracket:diff(hole):diff(cbore)
end

-- Bearing boss & through-bore on vertical flange
local boss = sdf.cylinder(4.8, 5.4, 0.4):rotate_y(math.pi / 2):translate(-%.1f, 0, 3.4)
local bore = sdf.cylinder(2.6, 12.0, 0):rotate_y(math.pi / 2):translate(-%.1f, 0, 3.4)
bracket = bracket:k(0.7):union(boss):diff(bore)

sdf.register("mounting_bracket", bracket, "#38bdf8")
`, sanitizeLuaComment(prompt), w, d, d*0.82, w*0.34, w*0.18, d*0.28, d*0.28, w*0.30, w*0.34)
	}
}

func sanitizeLuaComment(s string) string {
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.ReplaceAll(s, "\r", " ")
	if len(s) > 72 {
		s = s[:72]
	}
	return s
}
