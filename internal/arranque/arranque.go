// Package arranque fija los valores por defecto del router y se niega a
// arrancar con una configuración insegura (13 H-GQL-03, R525).
//
// Hace falta porque Cosmo expande ${VAR} sin avisar si falta: `enabled: ` queda
// vacío y toma el valor por defecto de Cosmo, que es abierto (introspección sí,
// bloqueo de operaciones no persistidas no).
package arranque

import (
	"errors"
	"fmt"
	"net"
	"os"
	"slices"
	"strings"

	"github.com/wundergraph/cosmo/router/pkg/config"
)

// Sin la variable, el router se comporta como en producción.
var porDefecto = map[string]string{
	"SV_ENV":                  "prod",
	"SV_HTTP_ADDR":            "0.0.0.0:8080",
	"SV_GQL_INTROSPECCION":    "false",
	"SV_GQL_SOLO_PERSISTIDAS": "true",
	"SV_GQL_COSTO_MAX":        "3000",
	"SV_GQL_SUPERGRAFO":       "/grafo/supergrafo.json",
	"SV_GQL_OPERACIONES":      "/ops",
	"SV_NATS_URL":             "nats://nats:4222",
	"SV_NATS_USER":            "graphql",
	"SV_OTEL_HABILITADO":      "true",
	"SV_OTEL_ENDPOINT":        "http://otel-collector:4317",
	"CONFIG_PATH":             "/config/config.yaml",
}

var obligatorias = []string{"SV_IDP_ISSUER", "SV_IDP_JWKS_URL", "SV_NATS_PASSWORD"}

// Únicos ambientes donde se puede abrir la introspección o admitir operaciones
// no persistidas (R525). Cualquier otro valor de SV_ENV cuenta como producción.
var abribles = []string{"local", "ci", "staging"}

// Preparar completa el entorno y verifica la configuración efectiva, la misma
// que cargará Cosmo.
func Preparar() error {
	for k, v := range porDefecto {
		if os.Getenv(k) == "" {
			if err := os.Setenv(k, v); err != nil {
				return err
			}
		}
	}
	// Cosmo envía datos de uso a PostHog si no se le dice lo contrario.
	if err := os.Setenv("COSMO_TELEMETRY_DISABLED", "true"); err != nil {
		return err
	}
	for _, k := range obligatorias {
		if os.Getenv(k) == "" {
			return fmt.Errorf("falta la variable %s", k)
		}
	}
	res, err := config.LoadConfig(strings.Split(os.Getenv("CONFIG_PATH"), ","))
	if err != nil {
		return err
	}
	return Verificar(os.Getenv("SV_ENV"), &res.Config)
}

// Verificar devuelve todo lo que esté abierto y no deba estarlo en ese ambiente.
func Verificar(ambiente string, c *config.Config) error {
	var errs []error
	exigir := func(ok bool, que string) {
		if !ok {
			errs = append(errs, fmt.Errorf("SV_ENV=%s: %s", ambiente, que))
		}
	}
	// En todos los ambientes
	exigir(c.Authorization.RequireAuthentication, "authorization.require_authentication debe estar activo")
	exigir(c.WebSocket.Authentication.FromInitialPayload.Enabled, "el WebSocket debe validar el token de connection_init")
	exigir(!c.DevelopmentMode, "dev_mode debe estar apagado")
	exigir(!c.PlaygroundConfig.Enabled, "el playground debe estar apagado")

	if !slices.Contains(abribles, ambiente) {
		b := c.SecurityConfiguration.BlockNonPersistedOperations
		exigir(!c.IntrospectionConfig.Enabled, "la introspección debe estar apagada (SV_GQL_INTROSPECCION=false)")
		exigir(b.Enabled && b.Condition == "", "solo se admiten operaciones persistidas (SV_GQL_SOLO_PERSISTIDAS=true)")
	}
	return errors.Join(errs...)
}

// DireccionLocal es a dónde pregunta el healthcheck: el puerto de SV_HTTP_ADDR
// en el propio contenedor.
func DireccionLocal() string {
	dir := os.Getenv("SV_HTTP_ADDR")
	if dir == "" {
		dir = porDefecto["SV_HTTP_ADDR"]
	}
	_, puerto, err := net.SplitHostPort(dir)
	if err != nil {
		return dir
	}
	return net.JoinHostPort("127.0.0.1", puerto)
}
