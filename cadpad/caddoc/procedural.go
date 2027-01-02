// Copyright (c) 2026 Neomantra Corp.
// SPDX-License-Identifier: MIT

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
	case strings.Contains(lower, "bolt") || strings.Contains(lower, "screw") || strings.Contains(lower, "nut") || strings.Contains(lower, "thread") || strings.Contains(lower, "fastener"):
		return fmt.Sprintf(`local sdf = require("sdf")

-- ISO M8 hex bolt & mating knurled collar nut ("`+"%s"+`")
local bolt = sdf.bolt({
  m = 8,
  total_length = 22,
  shank_length = 6,
  style = "hex",
}):translate(-9.0, 0, 0)

local nut = sdf.nut({
  m = 8,
  style = "hex",
  tolerance = 0.15,
}):translate(9.0, 0, -4.0)

sdf.register("iso_m8_bolt", bolt, "#38bdf8")
sdf.register("iso_m8_nut", nut, "#f59e0b")
`, sanitizeLuaComment(prompt))

	case strings.Contains(lower, "gear") || strings.Contains(lower, "wheel") || strings.Contains(lower, "sprocket") || strings.Contains(lower, "pulley"):
		teeth := 10 + (seed % 6)
		return fmt.Sprintf(`local sdf = require("sdf")

-- Parametric %d-tooth flanged spur gear ("`+"%s"+`")
local outer_r = 14.0
local thick = 5.0
local body = sdf.cylinder(outer_r - 1.6, thick, 0.35)

local tooth = sdf.box(3.4, 2.3, thick, 0.25):translate(outer_r - 1.1, 0, 0)
body = body:k(0.35):union(tooth:circ_array(%d))

local hub = sdf.cylinder(6.2, thick + 3.2, 0.4)
body = body:k(0.6):union(hub)

-- Lightening pockets + keyway bore
local pocket = sdf.cylinder(2.0, thick + 4.0, 0):translate(9.2, 0, 0):circ_array(6)
local bore = sdf.cylinder(3.0, thick + 8.0, 0)
local keyway = sdf.box(2.0, 1.6, thick + 8.0, 0):translate(3.0, 0, 0)
body = body:diff(pocket):diff(bore:union(keyway))

sdf.register("spur_gear", body, "#38bdf8")
`, teeth, sanitizeLuaComment(prompt), teeth)

	case strings.Contains(lower, "sign") || strings.Contains(lower, "badge") || strings.Contains(lower, "nameplate") || strings.Contains(lower, "text") || strings.Contains(lower, "engrave"):
		return fmt.Sprintf(`local sdf = require("sdf")

-- Engraved ISO-3098 aluminum nameplate ("`+"%s"+`")
local plate = sdf.rect(34, 14, 2.2):extrude(2.6)
local hole = sdf.cylinder(1.6, 6.0, 0)
plate = plate:diff(hole:translate(-13.5, 0, 0)):diff(hole:translate(13.5, 0, 0))

local lettering = sdf.text("NEBULA", 4.4):extrude(1.0):translate(0, 0, 1.5)

sdf.register("nameplate", plate, "#64748b")
sdf.register("iso_lettering", lettering, "#38bdf8")
`, sanitizeLuaComment(prompt))

	case strings.Contains(lower, "enclosure") || strings.Contains(lower, "case") || strings.Contains(lower, "housing") || strings.Contains(lower, "box"):
		return fmt.Sprintf(`local sdf = require("sdf")

-- Vented sensor enclosure with mounting ears & M3 PCB standoffs ("`+"%s"+`")
local outer = sdf.box(32, 22, 12, 1.6)
local cavity = sdf.box(28.4, 18.4, 11.0, 0.8):translate(0, 0, 1.8)
local ear = sdf.sketch()
  :xy(0, -4.5)
  :xy(5.0, -3.2):smooth(1.2, 4)
  :xy(5.0, 3.2):smooth(1.2, 4)
  :xy(0, 4.5)
  :polygon()
  :diff(sdf.circle(1.6):translate(2.6, 0))
  :extrude(2.4)
local ears = ear:translate(15.5, 0, -4.8):mirror(true, false, false)
local shell = outer:k(0.6):union(ears):diff(cavity)

-- Side ventilation slots
for i = -2, 2 do
  local slot = sdf.box(1.4, 26, 6.0, 0.3):translate(i * 3.4, 0, 1.2)
  shell = shell:diff(slot)
end

-- Four PCB mounting standoffs aligned to floor via :bounds()
local floor_z = cavity:bounds().min.z
local post = sdf.cylinder(2.2, 6.4, 0.2):diff(sdf.cylinder(1.25, 8.0, 0))
local bosses = post:array(2, 2, 1, 23.0, 13.6, 0):center_xy():ground(floor_z)

sdf.register("enclosure_shell", shell, "#38bdf8")
sdf.register("pcb_standoffs", bosses, "#f59e0b")
`, sanitizeLuaComment(prompt))

	case strings.Contains(lower, "rocket") || strings.Contains(lower, "tower") || strings.Contains(lower, "lander") || strings.Contains(lower, "turret"):
		return fmt.Sprintf(`local sdf = require("sdf")

-- Revolved pressure hull + swept fins ("`+"%s"+`")
local bell_profile = sdf.sketch()
  :xy(0.0, -9.5)
  :xy(4.2, -9.5)
  :xy(2.6, -5.8):smooth(1.0, 5)
  :xy(6.4, -5.0):smooth(1.2, 5)
  :xy(6.4, 5.5):smooth(2.5, 6)
  :xy(0.0, 11.5)
  :polygon()
local hull = bell_profile:revolve(0):rotate_x(math.pi / 2)

local fin = sdf.box(5.5, 1.1, 8.0, 0.25):translate(7.2, 0, -4.2):circ_array(4)
local porthole = sdf.cylinder(2.0, 6.0, 0.2):rotate_y(math.pi / 2):translate(5.2, 0, 3.2)
hull = hull:diff(porthole)

sdf.register("lander_hull", hull, "#7dd3fc")
sdf.register("landing_fins", fin, "#fb923c")
`, sanitizeLuaComment(prompt))

	default:
		// Signature flanged precision mounting bracket with filleted 2D sketch gusset & counterbored holes.
		w := 26.0 + float64(seed%5)*2.0
		d := 18.0 + float64((seed/5)%4)*2.0
		return fmt.Sprintf(`local sdf = require("sdf")

-- Precision flanged CAD mounting bracket ("`+"%s"+`")
local base = sdf.box(%.1f, %.1f, 3.6, 0.6):translate(0, 0, -5.2)
local wall_x = -%.1f
local wall = sdf.box(4.0, %.1f, 14.0, 0.6):translate(wall_x, 0, 0.8)

local rib_2d = sdf.sketch()
  :xy(0, 0)
  :xy(9.5, 0):chamfer(1.2)
  :xy(0, 9.5):smooth(1.5, 5)
  :polygon()
local gusset = rib_2d:extrude(3.0)
  :rotate_x(math.pi / 2)
  :translate(wall_x + 1.8, 0, -3.6)

local bracket = base:k(1.0):union(wall):k(0.7):union(gusset)

-- Counterbored mounting holes on base plate
for _, y in ipairs({ -%.1f, %.1f }) do
  local hole = sdf.cylinder(2.1, 10.0, 0):translate(4.5, y, -5.2)
  local cbore = sdf.cylinder(3.6, 3.0, 0):translate(4.5, y, -3.6)
  bracket = bracket:diff(hole):diff(cbore)
end

-- Bearing boss & through-bore on vertical flange
local boss = sdf.cylinder(4.8, 5.4, 0.4):rotate_y(math.pi / 2):translate(wall_x + 1.2, 0, 3.4)
local bore = sdf.cylinder(2.6, 12.0, 0):rotate_y(math.pi / 2):translate(wall_x, 0, 3.4)
bracket = bracket:k(0.7):union(boss):diff(bore)

sdf.register("mounting_bracket", bracket, "#38bdf8")
`, sanitizeLuaComment(prompt), w, d, w*0.34, d*0.82, d*0.28, d*0.28)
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
