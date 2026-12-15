-- module: motors.nema17 (Improved)
-- This module creates an improved bracket for mounting a NEMA-17 stepper motor
-- Features: Better motor cutout, reinforced mounting points, and improved aesthetics

local sdf = require("sdf")
local M = {}

function M.bracket(opts)
  local opts = opts or {}
  local thickness = opts.thickness or 3
  local motor_width = opts.motor_width or 42.3
  local motor_height = opts.motor_height or 42.3
  local motor_depth = opts.motor_depth or 35
  local shaft_diameter = opts.shaft_diameter or 5
  local mounting_hole_spacing = opts.mounting_hole_spacing or 31
  local mounting_hole_diameter = opts.mounting_hole_diameter or 3.2
  local reinforcement_thickness = opts.reinforcement_thickness or 1.5
  
  -- Main bracket plate with some extra material for reinforcement
  local bracket = sdf.box(motor_width + 10, motor_height + 10, thickness)
  
  -- Cut out the motor shape with a more realistic profile
  local motor_cutout = sdf.box(motor_width, motor_height, thickness + 1)
  bracket = bracket:diff(motor_cutout)
  
  -- Cut out the shaft hole (centered)
  local shaft_hole = sdf.cylinder(shaft_diameter/2, thickness + 1)
  bracket = bracket:diff(shaft_hole:translate(0, 0, 0))
  
  -- Create mounting holes with reinforcement
  local hole = sdf.cylinder(mounting_hole_diameter/2, thickness + 1)
  
  -- Add reinforcement around mounting holes
  local reinforcement = sdf.box(mounting_hole_spacing + 6, mounting_hole_spacing + 6, thickness + reinforcement_thickness)
  bracket = bracket:diff(reinforcement:translate(-mounting_hole_spacing/2, -mounting_hole_spacing/2, 0))
  
  -- Create actual mounting holes
  bracket = bracket:diff(hole:translate(-mounting_hole_spacing/2, -mounting_hole_spacing/2, 0))
  bracket = bracket:diff(hole:translate(mounting_hole_spacing/2, -mounting_hole_spacing/2, 0))
  bracket = bracket:diff(hole:translate(-mounting_hole_spacing/2, mounting_hole_spacing/2, 0))
  bracket = bracket:diff(hole:translate(mounting_hole_spacing/2, mounting_hole_spacing/2, 0))
  
  -- Add some reinforcement ribs for structural integrity
  local rib1 = sdf.box(3, motor_height + 10, thickness/2)
  bracket = bracket:union(rib1:translate(-motor_width/2 - 5, 0, 0))
  
  local rib2 = sdf.box(3, motor_height + 10, thickness/2)
  bracket = bracket:union(rib2:translate(motor_width/2 + 5, 0, 0))
  
  return bracket
end

return M
