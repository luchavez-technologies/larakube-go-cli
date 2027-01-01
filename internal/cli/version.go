package cli

import "runtime/debug"

// version is the module's own version, which Go records for both tagged builds and go install.
func version() string {
	info, ok := debug.ReadBuildInfo()
	if !ok || info.Main.Version == "" {
		return "(devel)"
	}

	return info.Main.Version
}
