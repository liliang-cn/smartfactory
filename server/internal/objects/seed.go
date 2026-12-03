package objects

import (
	"embed"
	"encoding/json"
	"strings"
)

// The records a built-in demo company starts with, one file per company (seed/<company>.json).
//
//go:embed seed/*.json
var seeds embed.FS

// SeedOf is the bundle a built-in company starts with (nil for every other).
func SeedOf(company string) *Bundle {
	raw, err := seeds.ReadFile("seed/" + strings.ReplaceAll(company, "/", "") + ".json")
	if err != nil {
		return nil
	}
	var b Bundle
	if json.Unmarshal(raw, &b) != nil {
		return nil
	}
	return &b
}
