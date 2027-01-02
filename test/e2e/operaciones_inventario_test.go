//go:build e2e

package e2e_test

import (
	"fmt"
	"maps"
	"math/rand/v2"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/sygns13/sisventas-v2-libs-go/auth/testkit/kc"
)

// inventarioE2E: lo que dejó moverInventario, para los casos de Inventario de TestE2E_Operaciones.
type inventarioE2E struct {
	origen, destino, conteos obj
	lote, vence              string
	orden, version           int
	ingreso, traslado        struct{ ID, CreadoEn string }
	// Salida y entrada de la transferencia, e ingreso.
	movimientos []movimientoE2E
	retirar     func(est, cantidad string)
	vaciar      func()
}

type movimientoE2E struct {
	ID, Tipo, CantidadBase, RegistradoEn string
	Producto                             obj
}

// movimiento i como lo piden los paneles, con los campos extra.
func (i inventarioE2E) movimiento(n int, extra obj) obj {
	m := i.movimientos[n]
	o := obj{"__typename": "Movimiento", "id": m.ID, "tipo": m.Tipo, "cantidadBase": m.CantidadBase, "producto": m.Producto}
	maps.Copy(o, extra)
	return o
}

// moverInventario enciende el inventario de B, ingresa 7 unidades en un lote y transfiere 2 a otro almacén. Los ids y las horas
// se leen sin persistir; lo demás lo fija cada caso.
func moverInventario(t *testing.T, b sesion, est, prod, uni, marca string) inventarioE2E {
	t.Helper()
	otro := b.crear(t, "/organizacion/establecimientos", obj{
		"nombre": "Almacén " + marca, "codigo": marca + "B", "codigoSunat": strconv.Itoa(1000 + rand.IntN(9000)), //nolint:gosec // G404: dato de prueba
		"esPuntoVenta": false, "esAlmacen": true, "direccion": "Jr. E2E 3", "ubigeo": "150101",
	})
	encenderInventario(t, b)
	esperar(t, "el producto y los dos almacenes en las réplicas de inventario", 20*time.Second, func() bool {
		return existe(t, "inventario", `SELECT EXISTS (SELECT 1 FROM r_productos WHERE id = $1)
			AND (SELECT count(*) FROM r_establecimientos WHERE id IN ($2, $3)) = 2`, prod, est, otro)
	})
	r := inventarioE2E{
		origen:  obj{"__typename": "Establecimiento", "id": est, "nombre": "Tienda " + marca},
		destino: obj{"__typename": "Establecimiento", "id": otro, "nombre": "Almacén " + marca},
		vence:   time.Now().AddDate(1, 0, 0).Format(time.DateOnly),
	}
	r.retirar = func(est, cantidad string) {
		t.Helper()
		b.api(t, http.MethodPost, "/inventario/movimientos", obj{"tipo": "RETIRO", "establecimientoId": est, "motivoCodigo": "MERMA",
			"lineas": []obj{{"productoId": prod, "productoUnidadId": uni, "cantidad": cantidad}}}, http.StatusCreated, nil)
	}
	r.vaciar = func() {
		for _, e := range []string{est, otro} {
			var s struct {
				Producto struct{ Existencias *struct{ FisicoBase string } }
			}
			b.leer(t, "query($p: ID!, $e: ID!) { producto(id: $p) { existencias(establecimientoId: $e) { fisicoBase } } }", obj{"p": prod, "e": e}, &s)
			if x := s.Producto.Existencias; x != nil && x.FisicoBase != "0" {
				r.retirar(e, x.FisicoBase)
			}
		}
	}
	b.api(t, http.MethodPost, "/inventario/movimientos", obj{
		"tipo": "INGRESO_LIBRE", "establecimientoId": est, "motivoCodigo": "STOCK_INICIAL", "motivo": "e2e",
		"lineas": []obj{{"productoId": prod, "productoUnidadId": uni, "cantidad": "7", "costoUnitario": "2",
			"loteNuevo": obj{"codigo": marca, "fechaVencimiento": r.vence}}},
	}, http.StatusCreated, nil)
	b.api(t, http.MethodPost, "/inventario/transferencias", obj{
		"origenId": est, "destinoId": otro, "motivo": "e2e", "guia": obj{"requerida": false},
		"lineas": []obj{{"productoId": prod, "productoUnidadId": uni, "cantidad": "2"}},
	}, http.StatusCreated, nil)

	var l struct {
		MovimientosHoy struct {
			Items []struct {
				ID, CreadoEn string
				Movimientos  []movimientoE2E
			}
		}
		Lotes struct {
			Items []struct {
				ID             string
				Orden, Version int
			}
		}
		ConteosPorEstado obj
	}
	b.leer(t, `query($e: ID!, $p: ID!) {
		movimientosHoy(establecimientoId: $e) { items { id creadoEn
			movimientos { id tipo cantidadBase registradoEn producto { __typename id nombre } } } }
		lotes(establecimientoId: $e, productoId: $p) { items { id orden version } }
		conteosPorEstado(establecimientoId: $e) { __typename todos bajo agotado }
	}`, obj{"e": est, "p": prod}, &l)
	if len(l.MovimientosHoy.Items) != 2 || len(l.Lotes.Items) != 1 {
		t.Fatalf("movimientos de la prueba: %+v", l)
	}
	traslado, ingreso := l.MovimientosHoy.Items[0], l.MovimientosHoy.Items[1]
	r.traslado.ID, r.traslado.CreadoEn = traslado.ID, traslado.CreadoEn
	r.ingreso.ID, r.ingreso.CreadoEn = ingreso.ID, ingreso.CreadoEn
	r.movimientos = append(traslado.Movimientos, ingreso.Movimientos...) //nolint:gocritic // appendAssign: no se reutiliza
	if got := fmt.Sprint(len(r.movimientos), r.movimientos[0].Tipo, r.movimientos[0].CantidadBase, r.movimientos[1].Tipo, r.movimientos[1].CantidadBase); got != "3TRANSFERENCIA_SALIDA-2TRANSFERENCIA_INGRESO2" {
		t.Fatalf("movimientos de la transferencia: %s", got)
	}
	r.lote, r.orden, r.version = l.Lotes.Items[0].ID, l.Lotes.Items[0].Orden, l.Lotes.Items[0].Version
	r.conteos = l.ConteosPorEstado
	return r
}

// probarStock: la suscripción persistida, por el router del stack (Traefik y NATS reales), avisa con cada movimiento. Mueve el
// stock del otro almacén para no cambiar lo que esperan los demás casos.
func probarStock(t *testing.T, b sesion, hash string, inv inventarioE2E) {
	t.Helper()
	est, _ := inv.destino["id"].(string)
	avisos := suscribirCon(t, b, obj{"variables": obj{"establecimientoId": est},
		"extensions": obj{"persistedQuery": obj{"version": 1, "sha256Hash": hash}}})
	esperar(t, "la suscripción en NATS", 20*time.Second, func() bool {
		return escucha(t, fmt.Sprintf("ui.%s.inventario.stock.%s", kc.TenantB, est))
	})
	inv.retirar(est, "1")
	select {
	case m := <-avisos:
		if quiere := fmt.Sprintf(`next{"data":{"stockActualizado":{"establecimientoId":%q,"__typename":"StockEstablecimiento"}}}`, est); m != quiere {
			t.Errorf("recibió %s\nse esperaba %s", m, quiere)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("no llegó el aviso")
	}
}
