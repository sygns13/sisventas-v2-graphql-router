//go:build e2e

package e2e_test

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sygns13/sisventas-v2-libs-go/auth/testkit/kc"
)

// stockActualizado de punta a punta (07-inventario T8, INV-NF4): movimiento por REST → outbox de inventario → NATS →
// router → Traefik → navegador, en menos de 2 s y solo para su empresa. El aviso trae la clave; los datos se vuelven a leer
// con productos { existencias }, que compone catalogo e inventario.
//
// Usa el router del stack. Con SV_E2E_SUPERGRAFO=<supergrafo.json>, una copia con ese supergrafo (para probar una versión de
// contratos antes de publicarla). La semilla tiene el módulo apagado en B: se enciende en la base mientras dura la prueba.
func TestE2E_StockActualizado(t *testing.T) {
	limpiar(t)
	defer limpiar(t)
	b := sesion{base: "https://app." + dominio(t), c: clienteHTTP(t)}
	issuer := "https://auth." + dominio(t) + "/realms/sisventas"
	idp := kc.Nuevo(t, issuer, b.c)
	b.tok = idp.Token(t, kc.AdminB)
	ws := b
	if ruta := os.Getenv("SV_E2E_SUPERGRAFO"); ruta != "" {
		sup, err := os.ReadFile(ruta) //nolint:gosec // G304: lo elige quien corre la prueba
		if err != nil {
			t.Fatal(err)
		}
		ws.base = routerDePrueba(t, sup, issuer, "http://keycloak:8080/realms/sisventas/protocol/openid-connect/certs")
	}
	a := ws
	a.tok = idp.Token(t, kc.VendA)

	marca := prefijo + strings.ToUpper(uuid.NewString()[:8])
	cat := b.crear(t, "/catalogo/categorias", obj{"nombre": marca})
	und := b.crear(t, "/catalogo/unidades-medida", obj{"nombre": marca, "abreviatura": "S" + marca[len(prefijo):], "codigoSunat": "NIU"})
	var prod struct {
		ID       string
		Unidades []struct{ ID string }
	}
	b.api(t, http.MethodPost, "/catalogo/productos", obj{
		"codigo": marca, "nombre": "Tinta " + marca, "categoriaId": cat, "afectacionIgv": "10",
		"unidades": []obj{{"unidadMedidaId": und, "factor": "1", "esBase": true}},
	}, http.StatusCreated, &prod)
	esperar(t, "el producto en la réplica de inventario", 20*time.Second, func() bool {
		return existe(t, "inventario", "SELECT EXISTS (SELECT 1 FROM r_productos WHERE id = $1)", prod.ID)
	})
	est := encenderInventario(t)

	const aviso = `subscription Inventario_Stock($e: ID!) { stockActualizado(establecimientoId: $e) { establecimiento { id } } }`
	suyo, ajeno := suscribir(t, ws, aviso, obj{"e": est}), suscribir(t, a, aviso, obj{"e": est})
	esperar(t, "las suscripciones en NATS", 20*time.Second, func() bool {
		return escucha(t, fmt.Sprintf("ui.%s.inventario.stock.%s", kc.TenantB, est)) && escucha(t, fmt.Sprintf("ui.%s.inventario.stock.%s", kc.TenantA, est))
	})
	mover := func(tipo, motivo string) {
		t.Helper()
		b.api(t, http.MethodPost, "/inventario/movimientos", obj{
			"tipo": tipo, "establecimientoId": est, "motivoCodigo": motivo,
			"lineas": []obj{{"productoId": prod.ID, "productoUnidadId": prod.Unidades[0].ID, "cantidad": "7"}},
		}, http.StatusCreated, nil)
	}
	recibir := func() {
		t.Helper()
		inicio := time.Now()
		select {
		case m := <-suyo:
			if want := fmt.Sprintf(`next{"data":{"stockActualizado":{"establecimiento":{"id":%q}}}}`, est); m != want {
				t.Errorf("recibió %s\nse esperaba %s", m, want)
			}
			if d := time.Since(inicio); d > 2*time.Second {
				t.Errorf("el aviso tardó %v", d)
			} else {
				t.Logf("el aviso llegó %v después de la respuesta REST", d)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("no llegó el aviso")
		}
	}
	mover("INGRESO_LIBRE", "STOCK_INICIAL")
	recibir()

	// Lo que hace la pantalla al recibirlo. En la copia de prueba, por WebSocket: Traefik solo le lleva esa ruta.
	const buscar = `query Venta_Stock($q: String!, $e: ID!) { productos(buscar: $q) { items { id existencias(establecimientoId: $e) { establecimiento { id } disponibleBase estado } } } }`
	select {
	case m := <-suscribir(t, ws, buscar, obj{"q": marca, "e": est}):
		if want := fmt.Sprintf(`next{"data":{"productos":{"items":[{"id":%q,"existencias":{"establecimiento":{"id":%q},"disponibleBase":"7","estado":"OK"}}]}}}`, prod.ID, est); m != want {
			t.Errorf("búsqueda con existencias:\nrecibió %s\nse esperaba %s", m, want)
		}
	case <-time.After(10 * time.Second):
		t.Error("la búsqueda con existencias no respondió")
	}

	mover("RETIRO", "MERMA")
	recibir()
	select {
	case m := <-ajeno:
		t.Errorf("el aviso de B llegó a A: %s", m)
	case <-time.After(500 * time.Millisecond):
	}
}

// encenderInventario deja ACTIVO el inventario de B, lo restaura al terminar y devuelve un establecimiento activo.
func encenderInventario(t *testing.T) (est string) {
	t.Helper()
	var on bool
	var estado string
	enB(t, "inventario", "app", func(ctx context.Context, tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, "SELECT modulo_on, estado FROM estado_tenant").Scan(&on, &estado); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "UPDATE estado_tenant SET modulo_on = true, estado = 'ACTIVO'"); err != nil {
			return err
		}
		return tx.QueryRow(ctx, "SELECT id::text FROM r_establecimientos WHERE activo ORDER BY id LIMIT 1").Scan(&est)
	})
	t.Cleanup(func() {
		enB(t, "inventario", "app", func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, "UPDATE estado_tenant SET modulo_on = $1, estado = $2", on, estado)
			return err
		})
	})
	return est
}
