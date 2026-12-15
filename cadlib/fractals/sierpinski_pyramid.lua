-- Sierpinski Pyramid Fractal Module
-- Creates a recursive Sierpinski pyramid fractal

local sdf = require("sdf")
local M = {}

-- Base pyramid (tetrahedron) - simplified for better 3D printing
function M.pyramid_base(size)
    -- Create a simple tetrahedron using a triangular prism
    local h = size * math.sqrt(2/3)  -- Height of regular tetrahedron
    local s = size / math.sqrt(2)    -- Side length of base triangle
    
    -- Create a triangular pyramid (tetrahedron)
    local pyramid = sdf.tri_prism(h, s)
    
    -- Rotate to point upwards
    pyramid = pyramid:rotate_x(math.pi/2):translate(0, 0, h/2)
    
    return pyramid
end

-- Simple Sierpinski pyramid with better visual appeal
function M.sierpinski_pyramid_simple(size, iterations)
    if iterations <= 0 then
        return M.pyramid_base(size)
    else
        local base = M.pyramid_base(size)
        local sub_size = size / 2
        
        -- Create 4 smaller pyramids at the corners (but not recursively for performance)
        local pyramid1 = M.pyramid_base(sub_size):translate(-sub_size, -sub_size, 0)
        local pyramid2 = M.pyramid_base(sub_size):translate(sub_size, -sub_size, 0)
        local pyramid3 = M.pyramid_base(sub_size):translate(-sub_size, sub_size, 0)
        local pyramid4 = M.pyramid_base(sub_size):translate(sub_size, sub_size, 0)
        
        -- Remove the smaller pyramids from the base
        return base:diff(pyramid1):diff(pyramid2):diff(pyramid3):diff(pyramid4)
    end
end

-- Create a more complex Sierpinski pyramid with multiple iterations
function M.sierpinski_pyramid(size, iterations)
    if iterations <= 0 then
        return M.pyramid_base(size)
    else
        local base = M.pyramid_base(size)
        local sub_size = size / 2
        
        -- Create 4 smaller pyramids at the corners (but not recursively for performance)
        local pyramid1 = M.sierpinski_pyramid(sub_size, iterations - 1):translate(-sub_size, -sub_size, 0)
        local pyramid2 = M.sierpinski_pyramid(sub_size, iterations - 1):translate(sub_size, -sub_size, 0)
        local pyramid3 = M.sierpinski_pyramid(sub_size, iterations - 1):translate(-sub_size, sub_size, 0)
        local pyramid4 = M.sierpinski_pyramid(sub_size, iterations - 1):translate(sub_size, sub_size, 0)
        
        -- Remove the smaller pyramids from the base
        return base:diff(pyramid1):diff(pyramid2):diff(pyramid3):diff(pyramid4)
    end
end

return M
