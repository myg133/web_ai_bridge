package engine

import (
	"fmt"

	"github.com/aibridge/ai-bridge/sidecar/internal/config"
)

// Registry 持有所有可用 engine。
type Registry struct {
	byName map[string]Engine
}

// NewRegistry 创建空注册表。
func NewRegistry() *Registry {
	return &Registry{byName: map[string]Engine{}}
}

// Register 注册一个 engine。
func (r *Registry) Register(e Engine) error {
	if e == nil || e.Name() == "" {
		return fmt.Errorf("cannot register engine with empty name")
	}
	if _, exists := r.byName[e.Name()]; exists {
		return fmt.Errorf("engine %q already registered", e.Name())
	}
	r.byName[e.Name()] = e
	return nil
}

// Get 按名字取 engine。
func (r *Registry) Get(name string) (Engine, bool) {
	e, ok := r.byName[name]
	return e, ok
}

// Names 返回已注册的 engine 名。
func (r *Registry) Names() []string {
	out := make([]string, 0, len(r.byName))
	for n := range r.byName {
		out = append(out, n)
	}
	return out
}

// LoadFromConfig 按配置构造 engine 并注册。
func (r *Registry) LoadFromConfig(engines map[string]config.EngineConfig) error {
	for name, ec := range engines {
		factory, ok := parserFactory(ec.Parser)
		if !ok {
			return fmt.Errorf("engine %q: unknown parser %q", name, ec.Parser)
		}
		e, err := New(Spec{
			Name:          name,
			Command:       ec.Command,
			Args:          ec.Args,
			ResumeArgs:    ec.ResumeArgs,
			Env:           ec.Env,
			ParserFactory: factory,
		})
		if err != nil {
			return fmt.Errorf("engine %q: %w", name, err)
		}
		if err := r.Register(e); err != nil {
			return err
		}
	}
	return nil
}
