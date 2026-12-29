package arranque

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// entorno deja solo las variables dadas, con la configuración real del repo.
func entorno(t *testing.T, vars map[string]string) {
	t.Helper()
	for k := range porDefecto {
		t.Setenv(k, "")
	}
	t.Setenv("COSMO_TELEMETRY_DISABLED", "")
	t.Setenv("CONFIG_PATH", "../../config/config.yaml")
	t.Setenv("SV_IDP_ISSUER", "https://auth.prueba/realms/sisventas")
	t.Setenv("SV_IDP_JWKS_URL", "http://keycloak:8080/certs")
	t.Setenv("SV_NATS_PASSWORD", "prueba")
	for k, v := range vars {
		t.Setenv(k, v)
	}
}

func TestPreparar(t *testing.T) {
	abierto := func(amb string) map[string]string {
		return map[string]string{"SV_ENV": amb, "SV_GQL_INTROSPECCION": "true", "SV_GQL_SOLO_PERSISTIDAS": "false"}
	}
	casos := []struct {
		nombre string
		vars   map[string]string
		falla  string // vacío = arranca
	}{
		{"sin variables queda cerrado", nil, ""},
		{"local abierto", abierto("local"), ""},
		{"ci abierto", abierto("ci"), ""},
		{"staging abierto", abierto("staging"), ""},
		{"prod abierto", abierto("prod"), "introspección"},
		{"ambiente desconocido abierto", abierto("Local"), "introspección"},
		{"sin SV_ENV y abierto", abierto(""), "introspección"},
		{"prod con introspección", map[string]string{"SV_GQL_INTROSPECCION": "true"}, "introspección"},
		{"prod con operaciones libres", map[string]string{"SV_GQL_SOLO_PERSISTIDAS": "false"}, "persistidas"},
		{"valor que no es booleano", map[string]string{"SV_GQL_SOLO_PERSISTIDAS": "si"}, "enabled"},
		{"sin issuer", map[string]string{"SV_IDP_ISSUER": ""}, "SV_IDP_ISSUER"},
		{"sin JWKS", map[string]string{"SV_IDP_JWKS_URL": ""}, "SV_IDP_JWKS_URL"},
		{"sin clave de NATS", map[string]string{"SV_NATS_PASSWORD": ""}, "SV_NATS_PASSWORD"},
	}
	for _, c := range casos {
		t.Run(c.nombre, func(t *testing.T) {
			entorno(t, c.vars)
			err := Preparar()
			if c.falla == "" && err != nil {
				t.Fatalf("no arranca: %v", err)
			}
			if c.falla != "" && (err == nil || !strings.Contains(err.Error(), c.falla)) {
				t.Fatalf("err = %v, se esperaba %q", err, c.falla)
			}
			if err == nil && os.Getenv("COSMO_TELEMETRY_DISABLED") != "true" {
				t.Fatal("la telemetría de Cosmo queda encendida")
			}
		})
	}
}

// Una configuración que se fusiona encima tampoco puede abrir lo que siempre va cerrado.
func TestPrepararConfiguracionAbierta(t *testing.T) {
	for clave, yaml := range map[string]string{
		"require_authentication": "authorization: { require_authentication: false }",
		"connection_init":        "websocket: { authentication: { from_initial_payload: { enabled: false } } }",
		"dev_mode":               "dev_mode: true",
		"playground":             "playground: { enabled: true }",
	} {
		t.Run(clave, func(t *testing.T) {
			extra := filepath.Join(t.TempDir(), "extra.yaml")
			if err := os.WriteFile(extra, []byte("version: \"1\"\n"+yaml+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			entorno(t, map[string]string{"SV_ENV": "local", "CONFIG_PATH": "../../config/config.yaml," + extra})
			if err := Preparar(); err == nil || !strings.Contains(err.Error(), clave) {
				t.Fatalf("err = %v, se esperaba %q", err, clave)
			}
		})
	}
}

func TestDireccionLocal(t *testing.T) {
	for dir, quiere := range map[string]string{"": "127.0.0.1:8080", ":9000": "127.0.0.1:9000", "0.0.0.0:81": "127.0.0.1:81"} {
		t.Setenv("SV_HTTP_ADDR", dir)
		if got := DireccionLocal(); got != quiere {
			t.Errorf("%q → %s, quiere %s", dir, got, quiere)
		}
	}
}
