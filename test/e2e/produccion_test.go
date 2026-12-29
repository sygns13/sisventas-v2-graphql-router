//go:build e2e

package e2e_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sygns13/sisventas-v2-libs-go/auth/testkit/kc"
)

// routerProduccion levanta la imagen con sus valores por defecto (producción) y espera a que esté lista.
func routerProduccion(t *testing.T, nombre string, opciones ...string) {
	t.Helper()
	docker(t, 20*time.Second, nil, "rm", "-f", nombre)
	t.Cleanup(func() { docker(t, 20*time.Second, nil, "rm", "-f", nombre) })
	args := append([]string{"run", "-d", "--name", nombre, "--read-only", "--cap-drop", "ALL", "--memory", "256m",
		"-e", "SV_IDP_ISSUER=https://auth." + dominio(t) + "/realms/sisventas",
		"-e", "SV_IDP_JWKS_URL=http://keycloak:8080/realms/sisventas/protocol/openid-connect/certs",
		"-e", "SV_NATS_PASSWORD=sin-usar", // el supergrafo no tiene suscripciones: no se conecta
	}, opciones...)
	docker(t, 30*time.Second, nil, append(args, "sisventas-v2/graphql-router:local")...)
	esperar(t, "el router de producción listo", 20*time.Second, func() bool {
		return exec.CommandContext(t.Context(), "docker", "exec", nombre, "/graphql-router", "salud").Run() == nil
	})
}

// La imagen con sus valores por defecto (producción), una operación persistida y solo la
// red sv-internal, que no tiene salida a Internet: arranca y sirve (GQL-NF5), admite solo
// lo persistido (H-GQL-03) y agrega menos de 10 ms de p95 (GQL-NF1).
func TestE2E_Produccion(t *testing.T) {
	const op = "query Prueba_Hora { horaServidor }"
	const nombre = "sv-graphql-router-e2e"
	h := sha256.Sum256([]byte(op))
	hash := hex.EncodeToString(h[:])
	ops := t.TempDir()
	cuerpo, _ := json.Marshal(obj{"version": 1, "body": op})
	// Legible por el usuario del contenedor (65532).
	for _, err := range []error{
		os.Chmod(ops, 0o755), //nolint:gosec // G302
		os.MkdirAll(filepath.Join(ops, "operaciones"), 0o755),
		os.WriteFile(filepath.Join(ops, "operaciones", hash+".json"), cuerpo, 0o644), //nolint:gosec // G306
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	tok := kc.Nuevo(t, "https://auth."+dominio(t)+"/realms/sisventas", clienteHTTP(t)).Token(t, kc.VendA)

	routerProduccion(t, nombre, "--network", "sv-internal", "-v", ops+":/ops:ro")

	js, err := filepath.Abs("produccion.js")
	if err != nil {
		t.Fatal(err)
	}
	salida := docker(t, 90*time.Second, []string{"TOKEN=" + tok}, "run", "--rm", "--network", "sv-internal",
		"-e", "TOKEN", "-e", "HASH="+hash, "-e", "ROUTER=http://"+nombre+":8080/graphql", "-e", "K6_NO_USAGE_REPORT=true",
		"-v", js+":/produccion.js:ro", env(t, "SV_IMG_K6", ""), "run", "--quiet", "/produccion.js")
	var r struct {
		Router, Directo   struct{ Med, P95 float64 }
		Errores, Omitidas int
	}
	if err := json.Unmarshal([]byte(salida[strings.LastIndex(salida, `{"router"`):]), &r); err != nil {
		t.Fatalf("%v: %s", err, salida)
	}
	t.Logf("consulta trivial, 100/s durante 10 s: router med %.2f ms, p95 %.2f ms; directo med %.2f ms, p95 %.2f ms; agrega p95 %.2f ms",
		r.Router.Med, r.Router.P95, r.Directo.Med, r.Directo.P95, r.Router.P95-r.Directo.P95)
	if r.Errores != 0 || r.Omitidas != 0 {
		t.Errorf("%d errores y %d peticiones omitidas", r.Errores, r.Omitidas)
	}
	if r.Router.P95 == 0 || r.Router.P95-r.Directo.P95 >= 10 {
		t.Errorf("GQL-NF1: el router agrega %.2f ms de p95, el máximo es 10", r.Router.P95-r.Directo.P95)
	}
}
