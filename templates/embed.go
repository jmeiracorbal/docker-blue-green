// Package templates exposes the declarative resources compiled into Blue-Green.
package templates

import "embed"

// Enumerate the required files explicitly, including the hidden dotenv template.
// A missing resource is a build error, not a runtime filesystem dependency.
//
//go:embed edge/compose.yml edge/Caddyfile edge/route.caddy.tmpl edge/openbao.caddy.tmpl
//go:embed scaffold/compose.yml scaffold/.env.example scaffold/bluegreen.yml
//go:embed workflows/blue-green.yml workflows/release.yml
//go:embed openbao/compose.yml openbao/server.hcl
//go:embed openbao/reader-policy.hcl.tmpl openbao/writer-policy.hcl.tmpl
//go:embed openbao/proxy.hcl.tmpl openbao/proxy.service.tmpl openbao/reconcile.service.tmpl openbao/reconcile.timer.tmpl
var resources embed.FS

// MustString returns an embedded, compile-time resource. Callers use fixed
// resource names; an unknown name is a programming error, never a fallback.
func MustString(name string) string {
	data, err := resources.ReadFile(name)
	if err != nil {
		panic(err)
	}
	return string(data)
}
