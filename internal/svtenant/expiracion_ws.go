package svtenant

import (
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gobwas/ws"
	"github.com/golang-jwt/jwt/v5"
)

// Cosmo valida el token solo en connection_init: sin esto la conexión sigue abierta y acepta
// consultas con el token vencido (R537). Se cierra en `exp`, haya o no actividad, con 4403:
// graphql-ws reconecta con ese código (y pide otro token), pero no con 4401 (R548).
const codigoVencido ws.StatusCode = 4403

var errTokenVencido = errors.New("token expirado")

type vida struct {
	reloj   atomic.Pointer[time.Timer]
	vencida atomic.Bool

	mu      sync.Mutex     // escrituras
	salida  contadorTramas // para no partir una trama de Cosmo con la de cierre
	cerrada bool           // la trama de cierre ya salió: lo que escriba Cosmo después se descarta
}

// programarCierre lee `exp` de connection_init. No verifica la firma: eso lo hace Cosmo con
// el mismo mensaje, y si el token no sirve cierra la conexión. Aquí solo se acorta su vida.
func (c *conexionWS) programarCierre(init []byte) {
	if exp, ok := expiracion(init); ok {
		c.vida.reloj.Store(time.AfterFunc(time.Until(exp), c.vencer))
	}
}

func expiracion(init []byte) (time.Time, bool) {
	var m struct {
		Payload map[string]json.RawMessage `json:"payload"`
	}
	var aut string
	if json.Unmarshal(init, &m) != nil || json.Unmarshal(m.Payload["Authorization"], &aut) != nil {
		return time.Time{}, false
	}
	partes := strings.Fields(aut)
	if len(partes) == 0 {
		return time.Time{}, false
	}
	claims := jwt.MapClaims{}
	if _, _, err := jwt.NewParser().ParseUnverified(partes[len(partes)-1], claims); err != nil {
		return time.Time{}, false
	}
	exp, err := claims.GetExpirationTime()
	if err != nil || exp == nil {
		return time.Time{}, false
	}
	return exp.Time, true
}

// vencer despierta la lectura de Cosmo, que falla y libera la conexión con sus
// suscripciones, y manda la trama de cierre. No cierra el socket: en Linux, Cosmo busca la
// conexión por su descriptor, y otra nueva podría reutilizarlo antes de que la libere.
func (c *conexionWS) vencer() {
	c.vida.vencida.Store(true)
	_ = c.SetReadDeadline(time.Now())
	if r, ok := c.Conn.(interface{ CloseRead() error }); ok {
		_ = r.CloseRead() // epoll solo avisa si cambia el socket
	}
	c.vida.mu.Lock()
	defer c.vida.mu.Unlock()
	c.cerrarEntreTramas()
}

// cerrarEntreTramas requiere mu.
func (c *conexionWS) cerrarEntreTramas() {
	if c.vida.cerrada || !c.vida.vencida.Load() || !c.vida.salida.entreTramas() {
		return
	}
	c.vida.cerrada = true
	_ = c.SetWriteDeadline(time.Now().Add(time.Second))
	_ = ws.WriteFrame(c.Conn, ws.NewCloseFrame(ws.NewCloseFrameBody(codigoVencido, errTokenVencido.Error())))
}

func (c *conexionWS) Write(p []byte) (int, error) {
	c.vida.mu.Lock()
	defer c.vida.mu.Unlock()
	if c.cerrarEntreTramas(); c.vida.cerrada {
		return len(p), nil
	}
	n, err := c.Conn.Write(p)
	_ = c.vida.salida.avanzar(p[:n])
	c.cerrarEntreTramas()
	return n, err
}

// Close no espera a mu: cerrar debe poder interrumpir una escritura bloqueada.
func (c *conexionWS) Close() error {
	if r := c.vida.reloj.Load(); r != nil {
		r.Stop()
	}
	return c.Conn.Close()
}
