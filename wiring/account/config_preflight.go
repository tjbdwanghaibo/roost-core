package account

import (
	"github.com/spf13/viper"
	"github.com/tjbdwanghaibo/roost-core/framework/app"
)

// A collaborator opts in by implementing app.ModConfigSchema. Inspection must
// not bind it to a registry or run any of its lifecycle or business methods.
func (m *Mod) configDeclarations() []app.ConfigSchema {
	decls := []app.ConfigSchema{app.SchemaOf(config{})}
	for _, c := range [...]any{m.verifier, m.allocator, m.nameRules} {
		if source, ok := c.(app.ModConfigSchema); ok {
			decls = append(decls, source.ConfigSchema())
		}
	}
	return decls
}

// ConfigSchema includes only the host's actual collaborators. Keep duplicate
// declarations: App's merge must diagnose disagreements, including when printing.
func (m *Mod) ConfigSchema() app.ConfigSchema {
	decls := m.configDeclarations()
	if len(decls) == 1 {
		return decls[0]
	}
	var combined app.ConfigSchema
	for _, d := range decls {
		combined.Keys = append(combined.Keys, d.Keys...)
	}
	return combined
}

// CheckConfig accepts Mods and inspects only their declarations. Embedding the
// narrow app.Mod interface (not *Mod) does not forward CheckConfigAcrossMods.
// The views are never registered with an App.
type declarationView struct {
	app.Mod
	schema app.ConfigSchema
}

func (v declarationView) ConfigSchema() app.ConfigSchema { return v.schema }

// CheckConfigAcrossMods preserves each declaration's typed ValidateConfig,
// which a combined key list (or a generator snapshot) cannot carry. Reuse App's
// Viper source and production detection rather than guessing from a map of YAML.
func (m *Mod) CheckConfigAcrossMods(cfg *viper.Viper, _ func(app.ModName) bool) error {
	decls := m.configDeclarations()
	if len(decls) == 1 {
		return nil // ConfigSchema returned the original, typed host declaration.
	}
	views := make([]app.Mod, 0, len(decls))
	for _, d := range decls {
		views = append(views, declarationView{Mod: m, schema: d})
	}
	return app.CheckConfig(cfg, views...)
}
