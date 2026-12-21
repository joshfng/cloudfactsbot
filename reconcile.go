package main

import (
	"bytes"
	"context"
	"fmt"
	"log"
	"strings"

	goclientnew "github.com/confighub/sdk/core/openapi/goclient-new"
)

type observer interface {
	observe(ctx context.Context) (map[string]Value, error)
}

type reconciler struct {
	hub     *hubClient
	sources []sourceConfig
	obs     map[string]observer
}

// cycle reconciles every source once. One source failing does not stop the
// others.
func (r *reconciler) cycle(ctx context.Context) {
	for _, s := range r.sources {
		changed, err := r.reconcile(ctx, s)
		switch {
		case err != nil:
			log.Printf("[ERROR] %s: %v", s.ID, err)
		case changed != "":
			log.Printf("[INFO] %s: wrote %s/%s: %s", s.ID, s.Space, s.Unit, changed)
		default:
			log.Printf("[DEBUG] %s: no change", s.ID)
		}
	}
}

// reconcile observes one source and writes its fact unit if the facts moved.
// It returns a description of what moved, or "" when nothing did.
func (r *reconciler) reconcile(ctx context.Context, s sourceConfig) (string, error) {
	observed, err := r.obs[s.ID].observe(ctx)
	if err != nil {
		// Keep the last good revision; never empty the unit on a read error.
		return "", fmt.Errorf("observing source (unit left as is): %w", err)
	}
	outputs, skipped, err := selectOutputs(observed, s.Include)
	if err != nil {
		return "", err
	}
	if len(skipped) > 0 {
		log.Printf("[INFO] %s: skipped sensitive outputs: %s", s.ID, strings.Join(skipped, ", "))
	}
	if hits := screen(outputs); len(hits) > 0 {
		return "", fmt.Errorf("refusing to write: values look like secrets: %s", strings.Join(hits, ", "))
	}

	spaceID, err := r.hub.spaceID(ctx, s.Space)
	if err != nil {
		return "", err
	}
	unit, err := r.hub.findUnit(ctx, spaceID, s.Unit)
	if err != nil {
		return "", err
	}

	var existing []byte
	previous := map[string]string{}
	if unit != nil {
		if owner := unit.Labels[labelSource]; owner != s.ID {
			return "", fmt.Errorf("unit %s/%s is labeled %s=%q, not this source; refusing to write", s.Space, s.Unit, labelSource, owner)
		}
		if unit.DataSize > 0 {
			if existing, err = r.hub.downloadUnitData(ctx, spaceID, unit.UnitID); err != nil {
				return "", err
			}
			if previous, err = parseOutputs(existing); err != nil {
				return "", fmt.Errorf("parsing stored fact unit: %w", err)
			}
		}
	}

	// An empty observation over a populated unit is far more likely a wrong
	// prefix or a permissions change than every output being deleted.
	if len(outputs) == 0 {
		if live := countLive(previous); live > 0 {
			return "", fmt.Errorf("source returned no outputs but the unit holds %d; not emptying it", live)
		}
		if unit == nil {
			return "", fmt.Errorf("source returned no outputs; not creating an empty fact unit")
		}
	}

	// A key that disappears upstream is kept, with the placeholder as its
	// value. ConfigHub does not propagate a missing upstream path: a link
	// over it either fails (manual resolve) or passes over it and leaves the
	// consumer's old value in place (auto-update). The placeholder does
	// propagate, and vet-placeholders then blocks the consumer's release.
	tombstone(previous, outputs)

	rendered, err := render(s.ID, s.ConfigName, outputs)
	if err != nil {
		return "", err
	}
	if existing != nil && bytes.Equal(existing, rendered) {
		return "", nil
	}

	if unit == nil {
		unit, err = r.hub.createUnit(ctx, spaceID, goclientnew.Unit{
			Slug:                  s.Unit,
			ToolchainType:         factToolchain,
			Labels:                map[string]string{labelSource: s.ID},
			Annotations:           map[string]string{"cloudfactsbot.example/schema": factSchema},
			LastChangeDescription: "cloudfactsbot created fact unit for " + s.ID,
		})
		if err != nil {
			return "", err
		}
		log.Printf("[INFO] %s: created fact unit %s/%s", s.ID, s.Space, s.Unit)
	}

	moved := diffKeys(previous, outputs)
	if moved == "" {
		moved = "formatting"
	}
	desc := fmt.Sprintf("cloudfactsbot observed %s: %s", s.ID, moved)
	if err := r.hub.uploadUnitData(ctx, spaceID, unit.UnitID, rendered, desc); err != nil {
		return "", err
	}
	return moved, nil
}
