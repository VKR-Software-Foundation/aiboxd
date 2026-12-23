package usecase

import "aiboxd/internal/domain/sandbox/model"

// applyForkConfig copies the source's ports and environment onto the fork
// unless the command overrides them (a non-nil empty value clears).
func applyForkConfig(sb, src *model.Sandbox, cmd ForkCommand) error {
	ports := src.Ports()
	if cmd.Ports != nil {
		ports = cmd.Ports
	}
	env := src.Env()
	if cmd.Env != nil {
		env = cmd.Env
	}
	if err := sb.SetPorts(ports); err != nil {
		return err
	}
	sb.SetEnv(env)
	return nil
}
