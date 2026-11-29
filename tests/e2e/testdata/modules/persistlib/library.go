package persistlib

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/cloudboss/unobin/pkg/defaults"
	ubruntime "github.com/cloudboss/unobin/pkg/runtime"
	"github.com/cloudboss/unobin/pkg/sdk/cfg"
)

type Configuration struct {
	BaseDir      string `ub:"base-dir"`
	EventLogPath string `ub:"event-log-path"`
	Region       string `ub:"region"`
	Token        string `ub:"token,allow-nonpersistent"`
}

func (c Configuration) Defaults() []defaults.Default {
	return []defaults.Default{
		defaults.Value(c.BaseDir, "."),
		defaults.Value(c.EventLogPath, "events.ndjson"),
		defaults.Value(c.Region, "east"),
	}
}

func Library() *ubruntime.Library {
	return &ubruntime.Library{
		Compatibility: ubruntime.LibraryCompatibility{RequiredAPI: "1.2"},
		Name:          "persistlib",
		Description:   "Fixture library for compiled persistence e2e tests.",
		Configuration: &cfg.ConfigurationType[*Configuration]{
			Description: "Connection settings with allow-nonpersistent token.",
			New:         func() *Configuration { return &Configuration{} },
		},
		Resources: map[string]ubruntime.ResourceRegistration{
			"item": ubruntime.MakeResource[Item, *ItemOutput, *Configuration](
				ubruntime.ResourceDefinition[Item, *ItemOutput, *Configuration]{SchemaVersion: 1},
			),
			"base": ubruntime.MakeResource[Base, *BaseOutput, *Configuration](
				ubruntime.ResourceDefinition[Base, *BaseOutput, *Configuration]{SchemaVersion: 1},
			),
		},
		DataSources: map[string]ubruntime.DataSourceRegistration{
			"echo": ubruntime.MakeDataSource[Echo, *EchoOutput, *Configuration](),
		},
		Actions: map[string]ubruntime.ActionRegistration{
			"notify": ubruntime.MakeAction[Notify, *NotifyOutput, *Configuration](),
		},
	}
}

type eventEntry struct {
	Op       string `json:"op"`
	Kind     string `json:"kind"`
	Name     string `json:"name"`
	Region   string `json:"region"`
	HasToken bool   `json:"has-token"`
	TokenSeq string `json:"token-seq,omitempty"`
}

func appendEvent(c *Configuration, ev eventEntry) error {
	if c == nil {
		return nil
	}
	logPath := c.EventLogPath
	if !filepath.IsAbs(logPath) {
		logPath = filepath.Join(c.BaseDir, logPath)
	}
	if err := os.MkdirAll(filepath.Dir(logPath), 0o755); err != nil {
		return err
	}
	raw, err := json.Marshal(ev)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	_, err = f.Write(append(raw, '\n'))
	return err
}

func tokenSequence(token string) string {
	idx := strings.LastIndex(token, "-")
	if idx < 0 || idx+1 >= len(token) {
		return ""
	}
	return token[idx+1:]
}

func requireToken(c *Configuration) error {
	if c == nil || c.Token == "" {
		return errors.New("missing authentication token in library configuration")
	}
	return nil
}

type Item struct {
	Name  string
	Value string
}

type ItemOutput struct {
	ID    string
	Value string
}

func itemPath(c *Configuration, name string) string {
	return filepath.Join(c.BaseDir, "items", name+".json")
}

func (r *Item) Create(_ context.Context, c *Configuration) (*ItemOutput, error) {
	if err := requireToken(c); err != nil {
		return nil, err
	}
	out := &ItemOutput{ID: "item-" + r.Name, Value: r.Value}
	if err := writeJSON(itemPath(c, r.Name), out); err != nil {
		return nil, err
	}
	if err := appendEvent(c, eventEntry{
		Op: "create", Kind: "item", Name: r.Name, Region: c.Region,
		HasToken: true, TokenSeq: tokenSequence(c.Token),
	}); err != nil {
		return nil, err
	}
	return out, nil
}

func (r *Item) Read(
	_ context.Context, c *Configuration, prior ubruntime.Prior[Item, *ItemOutput, *Configuration],
) (*ItemOutput, error) {
	if err := requireToken(c); err != nil {
		return nil, err
	}
	out, err := readItemJSON(itemPath(c, prior.Inputs.Name))
	if err != nil {
		return nil, err
	}
	if err := appendEvent(c, eventEntry{
		Op: "read", Kind: "item", Name: prior.Inputs.Name, Region: c.Region,
		HasToken: true, TokenSeq: tokenSequence(c.Token),
	}); err != nil {
		return nil, err
	}
	return out, nil
}

func (r *Item) Update(
	_ context.Context, c *Configuration, prior ubruntime.Prior[Item, *ItemOutput, *Configuration],
) (*ItemOutput, error) {
	if err := requireToken(c); err != nil {
		return nil, err
	}
	out := &ItemOutput{ID: "item-" + r.Name, Value: r.Value}
	if err := writeJSON(itemPath(c, r.Name), out); err != nil {
		return nil, err
	}
	if err := appendEvent(c, eventEntry{
		Op: "update", Kind: "item", Name: prior.Inputs.Name, Region: c.Region,
		HasToken: true, TokenSeq: tokenSequence(c.Token),
	}); err != nil {
		return nil, err
	}
	return out, nil
}

func (r *Item) Delete(
	_ context.Context, c *Configuration, prior ubruntime.Prior[Item, *ItemOutput, *Configuration],
) error {
	if err := requireToken(c); err != nil {
		return err
	}
	if err := removeIfExists(itemPath(c, prior.Inputs.Name)); err != nil {
		return err
	}
	return appendEvent(c, eventEntry{
		Op: "delete", Kind: "item", Name: prior.Inputs.Name, Region: c.Region,
		HasToken: true, TokenSeq: tokenSequence(c.Token),
	})
}

type Base struct {
	Name string
}

type BaseOutput struct {
	ID string
}

func basePath(c *Configuration, name string) string {
	baseDir := "."
	if c != nil && c.BaseDir != "" {
		baseDir = c.BaseDir
	}
	return filepath.Join(baseDir, "bases", name+".json")
}

func (b *Base) Create(_ context.Context, c *Configuration) (*BaseOutput, error) {
	out := &BaseOutput{ID: "base-" + b.Name}
	if err := writeJSON(basePath(c, b.Name), out); err != nil {
		return nil, err
	}
	if err := appendEvent(c, eventEntry{
		Op: "create", Kind: "base", Name: b.Name, Region: regionOf(c),
	}); err != nil {
		return nil, err
	}
	return out, nil
}

func (b *Base) Read(
	_ context.Context, c *Configuration, prior ubruntime.Prior[Base, *BaseOutput, *Configuration],
) (*BaseOutput, error) {
	raw, err := os.ReadFile(basePath(c, prior.Inputs.Name))
	if errors.Is(err, os.ErrNotExist) {
		return nil, ubruntime.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	var out BaseOutput
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	if err := appendEvent(c, eventEntry{
		Op: "read", Kind: "base", Name: prior.Inputs.Name, Region: regionOf(c),
	}); err != nil {
		return nil, err
	}
	return &out, nil
}

func (b *Base) Update(
	_ context.Context, c *Configuration, _ ubruntime.Prior[Base, *BaseOutput, *Configuration],
) (*BaseOutput, error) {
	out := &BaseOutput{ID: "base-" + b.Name}
	if err := writeJSON(basePath(c, b.Name), out); err != nil {
		return nil, err
	}
	return out, nil
}

func (b *Base) Delete(
	_ context.Context, c *Configuration, prior ubruntime.Prior[Base, *BaseOutput, *Configuration],
) error {
	if err := removeIfExists(basePath(c, prior.Inputs.Name)); err != nil {
		return err
	}
	return appendEvent(c, eventEntry{
		Op: "delete", Kind: "base", Name: prior.Inputs.Name, Region: regionOf(c),
	})
}

type Echo struct {
	Name string
}

type EchoOutput struct {
	Value string
}

func (d *Echo) Read(_ context.Context, c *Configuration) (*EchoOutput, error) {
	if err := requireToken(c); err != nil {
		return nil, err
	}
	val := fmt.Sprintf("%s:%s", d.Name, c.Region)
	filePath := filepath.Join(c.BaseDir, "echo-"+d.Name+".txt")
	if raw, err := os.ReadFile(filePath); err == nil {
		val = strings.TrimSpace(string(raw))
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if err := appendEvent(c, eventEntry{
		Op: "read", Kind: "echo", Name: d.Name, Region: c.Region,
		HasToken: true, TokenSeq: tokenSequence(c.Token),
	}); err != nil {
		return nil, err
	}
	return &EchoOutput{Value: val}, nil
}

type Notify struct {
	Message string
}

type NotifyOutput struct {
	Sent string
}

func (a *Notify) Run(_ context.Context, c *Configuration) (*NotifyOutput, error) {
	if err := requireToken(c); err != nil {
		return nil, err
	}
	if err := appendEvent(c, eventEntry{
		Op: "action", Kind: "notify", Name: a.Message, Region: c.Region,
		HasToken: true, TokenSeq: tokenSequence(c.Token),
	}); err != nil {
		return nil, err
	}
	return &NotifyOutput{Sent: a.Message}, nil
}

func regionOf(c *Configuration) string {
	if c == nil {
		return ""
	}
	return c.Region
}

func writeJSON(path string, v any) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return os.WriteFile(path, raw, 0o600)
}

func readItemJSON(path string) (*ItemOutput, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, ubruntime.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	var out ItemOutput
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func removeIfExists(path string) error {
	err := os.Remove(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}
