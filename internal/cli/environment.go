package cli

import (
	"os"
	"path/filepath"

	"github.com/spf13/cobra"

	"github.com/gatework/bam-cli/internal/config"
	"github.com/gatework/netops/v2/bootstrap"
	"github.com/gatework/netops/v2/store/environment"
)

// A command resolves its environment once. Address replay only needs the
// database. A live read must use the same settings for scope and transport.
type commandEnvironment struct {
	name       string
	database   string
	configPath string
	settings   *config.Settings
}

func (o *options) queryDatabase(cmd *cobra.Command) (string, string, error) {
	env := &o.environment
	if env.name != "" {
		return env.database, env.name, nil
	}
	home, _ := os.UserHomeDir()
	layout := bootstrap.Env{App: "bam", Home: home, Environ: bootstrap.Environ(os.Environ())}
	explicit, _ := cmd.Flags().GetString("environment")
	name, _, _, err := layout.SuiteProfile(cmd.Context(), explicit, "")
	if err != nil {
		return "", "", usageError{err}
	}
	path, err := environment.Path(layout.DatabaseTarget(name), name)
	if err != nil {
		return "", "", usageError{err}
	}
	env.database, env.name = path, name
	return path, name, nil
}

func load(cmd *cobra.Command, o *options) (config.Settings, string, error) {
	env := &o.environment
	if env.settings != nil {
		return *env.settings, env.configPath, nil
	}
	_, name, err := o.queryDatabase(cmd)
	if err != nil {
		return config.Settings{}, "", err
	}
	settings, path, err := config.LoadEnvironment(cmd.Context(), o.path, name)
	if err != nil {
		return settings, path, usageError{err}
	}
	env.settings, env.configPath = &settings, path
	return settings, path, nil
}

// changeDirectory keeps the host workflow's journal independent from the
// reviewed object's journal. Neither is initialized by a directory lookup.
func changeDirectory(layout bootstrap.Env, name string, hosts bool) (string, error) {
	dir := layout.ToolDir(name)
	if layout.Managed() {
		dir = layout.Paths(name).Changes()
	} else if !hosts && dir != "" {
		dir = filepath.Join(dir, "changes")
	}
	if dir == "" {
		return "", bootstrap.ErrConfig
	}
	if hosts {
		dir = filepath.Join(dir, "hosts")
	}
	if layout.Managed() {
		if err := layout.CheckPath(dir); err != nil {
			return "", err
		}
	}
	return dir, nil
}
