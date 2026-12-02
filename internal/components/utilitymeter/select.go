package utilitymeter

import (
	"context"
	"slices"
	"sync"

	selectcomp "github.com/gonzalop/hago/internal/components/select"
	"github.com/gonzalop/hago/internal/entity"
)

// TariffSelect is the select.<meter> entity that switches between tariffs.
type TariffSelect struct {
	selectcomp.Entity
	entity.Restore

	mu            sync.Mutex
	tariffs       []string
	currentTariff *string
}

// NewTariffSelect creates a tariff selector entity.
func NewTariffSelect(name string, tariffs []string, yamlSlug, uniqueID string) *TariffSelect {
	tkey := "tariff"
	e := &TariffSelect{
		tariffs: slices.Clone(tariffs),
	}
	e.Attr.Name = entity.Set(&name)
	e.Attr.TranslationKey = entity.Set(&tkey)
	e.Attr.ShouldPoll = entity.Set(false)
	if uniqueID != "" {
		uid := uniqueID
		e.Attr.UniqueID = &uid
	}
	if yamlSlug != "" {
		e.SetEntityID(selectcomp.Domain + "." + yamlSlug)
	}
	return e
}

// Options implements selectcomp.Optioner.
func (e *TariffSelect) Options() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.tariffs
}

// CurrentOption implements selectcomp.Optioner.
func (e *TariffSelect) CurrentOption() *string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.currentTariff
}

// AddedToHass restores the last selected tariff or defaults to the first.
func (e *TariffSelect) AddedToHass(ctx context.Context) error {
	if err := e.Entity.AddedToHass(ctx); err != nil {
		return err
	}
	last := e.LastState()
	e.mu.Lock()
	if last != nil && slices.Contains(e.tariffs, last.State) {
		cur := last.State
		e.currentTariff = &cur
	} else if len(e.tariffs) > 0 {
		cur := e.tariffs[0]
		e.currentTariff = &cur
	}
	e.mu.Unlock()
	return nil
}

// SelectOption implements selectcomp.OptionSelecter.
func (e *TariffSelect) SelectOption(_ context.Context, option string) error {
	e.mu.Lock()
	cur := option
	e.currentTariff = &cur
	e.mu.Unlock()
	entity.WriteState(e)
	return nil
}
