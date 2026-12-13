package version

import "fmt"

// Build-time variables injected via -ldflags.
var (
	Version      = "v0.0.0-dev"
	Commit       = "none"
	BuildTime    = "unknown"
	UpdateRepo   = "kh813/otokuman"
	UpdatePubKey = "" // Base64 or minisign Ed25519 public key embedded at build time
)

func String() string {
	return fmt.Sprintf("otokuman %s (commit: %s, built: %s)", Version, Commit, BuildTime)
}
