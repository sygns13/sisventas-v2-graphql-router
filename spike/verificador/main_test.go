package verificador

import (
	"net/http"
	"os"
	"testing"
	"time"
)

// TestMain espera a que el router responda /health (hasta 60 s) antes de correr las pruebas.
func TestMain(m *testing.M) {
	limite := time.Now().Add(60 * time.Second)
	for time.Now().Before(limite) {
		if r, err := http.Get(routerURL + "/health"); err == nil {
			r.Body.Close()
			if r.StatusCode == 200 {
				break
			}
		}
		time.Sleep(time.Second)
	}
	os.Exit(m.Run())
}
