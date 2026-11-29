package backend

import (
	"github.com/andrew-codes/backroom/internal/config"
)

// secretSource reads secret values on the host. Tests replace it.
var secretSource config.SecretSource

// applyExecDefaults merges the definition's exec defaults into req. Precedence
// from lowest to highest: env, secrets, the request's own env. The request's
// Dir and User override workdir and user. Secret values only ever live in the
// returned request; they are not logged, stored or put on a command line.
func applyExecDefaults(d config.ExecDefaults, req ExecRequest) (ExecRequest, error) {
	var secrets map[string]string
	if !req.SkipSecrets {
		var err error
		if secrets, err = d.Resolve(secretSource); err != nil {
			return ExecRequest{}, err
		}
	}
	if len(d.Env) > 0 || len(secrets) > 0 || len(req.Env) > 0 {
		env := make(map[string]string, len(d.Env)+len(secrets)+len(req.Env))
		for _, m := range []map[string]string{d.Env, secrets, req.Env} {
			for k, v := range m {
				env[k] = v
			}
		}
		req.Env = env
	}
	if req.Dir == "" {
		req.Dir = d.Workdir
	}
	if req.User == "" {
		req.User = d.User
	}
	return req, nil
}
