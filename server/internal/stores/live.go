package stores

import (
	"context"
	"encoding/json"
	"time"
)

func jsonOf(v any) (string, error) {
	raw, err := json.Marshal(v)
	return string(raw), err
}

// Run gives each built-in demo company the stores its seed file holds, every few seconds (one
// created since is given them too), until ctx ends.
func (s *Service) Run(ctx context.Context) {
	tick := time.NewTicker(5 * time.Second)
	defer tick.Stop()
	for {
		s.Sync()
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// Sync seeds what each company starts with, once.
func (s *Service) Sync() {
	if s.Twin == nil {
		return
	}
	for _, c := range s.Twin.CompanyIDs() {
		if err := s.Seed(c); err != nil {
			s.Log.Warn("stores: seed", "company", c, "err", err)
		}
	}
}
