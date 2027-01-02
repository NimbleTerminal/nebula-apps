// Copyright (c) 2026 Neomantra Corp.
// SPDX-License-Identifier: MIT

// Package tripdoc implements WGSL shader assembly, up-to-16 named parameter
// controls, .trip.json preset compatibility, pure-Go naga validation with
// line-mapped diagnostics, undo/redo draft state, and Fantasy LLM tools for trippad.
package tripdoc

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"math"
	"math/rand/v2"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

// MaxParams is the maximum number of named uniform slider controls per shader
// (packed into 4 vec4<f32> uniform slots in gpu/shader@1).
const MaxParams = 16

// Param defines a single bounded numeric slider exposed as `fn p_<Name>() -> f32`
// inside a trippad WGSL shader.
type Param struct {
	Name    string  `json:"name"`
	Min     float32 `json:"min"`
	Max     float32 `json:"max"`
	Step    float32 `json:"step"`
	Default float32 `json:"default"`
}

// Preset is the portable `.trip.json` disk format compatible with
// fantasy-apps/cmd/trippad and ds4-go-playground/cmd/trippad.
type Preset struct {
	Name   string             `json:"name"`
	Shader string             `json:"shader"`
	Params []Param            `json:"params"`
	Values map[string]float32 `json:"values,omitempty"`
}

var paramIdentRE = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_]*$`)

func isFiniteF32(v float32) bool {
	return !math.IsNaN(float64(v)) && !math.IsInf(float64(v), 0)
}

// ValidateParams verifies up to 16 unique, valid identifier parameter definitions.
func ValidateParams(defs []Param) error {
	if len(defs) > MaxParams {
		return fmt.Errorf("at most %d parameters allowed (got %d)", MaxParams, len(defs))
	}
	seen := make(map[string]bool, len(defs))
	for _, p := range defs {
		if !paramIdentRE.MatchString(p.Name) || strings.Contains(p.Name, "__") || seen[p.Name] {
			return fmt.Errorf("invalid or duplicate parameter name %q", p.Name)
		}
		seen[p.Name] = true
		if !isFiniteF32(p.Min) || !isFiniteF32(p.Max) || !isFiniteF32(p.Step) || !isFiniteF32(p.Default) ||
			p.Min >= p.Max || p.Step <= 0 || p.Default < p.Min || p.Default > p.Max {
			return fmt.Errorf("invalid range, step, or default for parameter %q (min=%g max=%g step=%g default=%g)",
				p.Name, p.Min, p.Max, p.Step, p.Default)
		}
	}
	return nil
}

// Validate checks a Preset's shader body, parameter definitions, and overrides.
func (p Preset) Validate() error {
	if strings.TrimSpace(p.Name) == "" {
		return fmt.Errorf("preset name is required")
	}
	if strings.TrimSpace(p.Shader) == "" {
		return fmt.Errorf("preset shader body is required")
	}
	if err := ValidateParams(p.Params); err != nil {
		return err
	}
	known := make(map[string]Param, len(p.Params))
	for _, def := range p.Params {
		known[def.Name] = def
	}
	for k, v := range p.Values {
		if _, ok := known[k]; !ok {
			return fmt.Errorf("unknown preset parameter value %q", k)
		}
		if !isFiniteF32(v) {
			return fmt.Errorf("non-finite value for parameter %q", k)
		}
	}
	return nil
}

// ResolvedValues returns the 16-float uniform array and named map for p.
func (p Preset) ResolvedValues() ([MaxParams]float32, map[string]float32) {
	var arr [MaxParams]float32
	named := make(map[string]float32, len(p.Params))
	for i, def := range p.Params {
		if i >= MaxParams {
			break
		}
		v := def.Default
		if ov, ok := p.Values[def.Name]; ok && isFiniteF32(ov) {
			v = max(def.Min, min(def.Max, ov))
		}
		arr[i] = v
		named[def.Name] = v
	}
	return arr, named
}

// TripFilename appends `.trip.json` if not already present.
func TripFilename(path string) string {
	if !strings.HasSuffix(path, ".trip.json") {
		path += ".trip.json"
	}
	return path
}

// SavePreset atomically writes p as formatted `.trip.json`.
func SavePreset(path string, p Preset) error {
	if strings.TrimSpace(path) == "" {
		return fmt.Errorf("filename is required")
	}
	if err := p.Validate(); err != nil {
		return err
	}
	data, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return err
	}
	path = TripFilename(path)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".trippad-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if _, err := tmp.Write(append(data, '\n')); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// LoadPreset loads and validates a `.trip.json` preset from disk.
func LoadPreset(path string) (Preset, error) {
	var p Preset
	raw, err := os.ReadFile(TripFilename(path))
	if err != nil {
		return p, err
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return p, err
	}
	return p, p.Validate()
}

// RandomizeValues generates deterministic/step-snapped random values for defs.
func RandomizeValues(defs []Param, rng *rand.Rand) map[string]float32 {
	out := make(map[string]float32, len(defs))
	for _, d := range defs {
		var u float64
		if rng != nil {
			u = rng.Float64()
		} else {
			u = rand.Float64()
		}
		raw := float64(d.Min) + u*float64(d.Max-d.Min)
		if d.Step > 0 {
			steps := math.Round((raw - float64(d.Min)) / float64(d.Step))
			raw = float64(d.Min) + steps*float64(d.Step)
		}
		v := float32(math.Max(float64(d.Min), math.Min(float64(d.Max), raw)))
		out[d.Name] = v
	}
	return out
}

// GalleryEntry describes a content-addressed `.trip.json` archive entry.
type GalleryEntry struct {
	Path   string
	Saved  time.Time
	Preset Preset
}

// GalleryStore manages content-addressed `.trip.json` shader revisions on disk.
type GalleryStore struct {
	Dir string
	mu  sync.Mutex
}

// NewGalleryStore opens or creates dir as a shader preset gallery.
func NewGalleryStore(dir string) (*GalleryStore, error) {
	if strings.TrimSpace(dir) == "" {
		return nil, fmt.Errorf("gallery directory is required")
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(abs, 0o755); err != nil {
		return nil, err
	}
	return &GalleryStore{Dir: abs}, nil
}

// Save stores p under `<sha256>.trip.json` idempotently.
func (s *GalleryStore) Save(p Preset) (string, error) {
	if err := p.Validate(); err != nil {
		return "", err
	}
	raw, err := json.Marshal(p)
	if err != nil {
		return "", err
	}
	path := filepath.Join(s.Dir, fmt.Sprintf("%x.trip.json", sha256.Sum256(raw)))
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := os.Stat(path); err == nil {
		return path, nil
	}
	return path, SavePreset(path, p)
}

// List returns saved gallery presets ordered newest-first.
func (s *GalleryStore) List() ([]GalleryEntry, error) {
	files, err := os.ReadDir(s.Dir)
	if err != nil {
		return nil, err
	}
	var out []GalleryEntry
	for _, f := range files {
		if f.IsDir() || !strings.HasSuffix(f.Name(), ".trip.json") {
			continue
		}
		full := filepath.Join(s.Dir, f.Name())
		info, iErr := f.Info()
		if iErr != nil || !info.Mode().IsRegular() || info.Size() > 4<<20 {
			continue
		}
		p, lErr := LoadPreset(full)
		if lErr != nil {
			continue
		}
		out = append(out, GalleryEntry{Path: full, Saved: info.ModTime(), Preset: p})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Saved.Equal(out[j].Saved) {
			return out[i].Path < out[j].Path
		}
		return out[i].Saved.After(out[j].Saved)
	})
	return out, nil
}
