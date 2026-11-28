package nonpersistentconfig

import (
	"github.com/cloudboss/unobin/pkg/runtime"
	"github.com/cloudboss/unobin/pkg/sdk/cfg"
)

type Session struct {
	Name  string
	Token string `ub:"token,sensitive,allow-nonpersistent"`
}

type Configuration struct {
	Region   string
	Session  Session
	Sessions []Session
	ByName   map[string]Session
	Access   map[string]string `ub:"access,allow-nonpersistent"`
	Wrapped  cfg.Object[Session]
}

func Library() *runtime.Library {
	return &runtime.Library{
		Compatibility: runtime.LibraryCompatibility{RequiredAPI: "1.2"},
		Configuration: &cfg.ConfigurationType[*Configuration]{
			New: func() *Configuration { return &Configuration{} },
		},
	}
}
