// Package svtenant es el módulo del router que agrega lo que Cosmo no trae
// (13-graphql-lectura design §3, R167):
//
//   - SubscriptionOnCreate (hook EXPERIMENTAL de Cosmo): el tenant del subject
//     de una suscripción sale del token, nunca de un argumento. Las plantillas de
//     EDFS solo admiten {{ args.x }}, así que llevan el segmento literal
//     "_tenant_" y aquí se reemplaza. Falla cerrado.
//   - RouterOnRequest: solo POST y el handshake WebSocket, deadline global por
//     petición HTTP (H-GQL-03), tope de los mensajes WebSocket (limite_ws.go) y cierre de
//     la conexión cuando vence el token (expiracion_ws.go).
//   - OnReceiveEvents: no entrega eventos con el token vencido.
//   - Middleware y OnOriginRequest: alias de toda la operación, y deadline global
//     de las consultas por WebSocket (limites.go).
//   - OnOriginResponse: extensions.code también cuando el subgrafo no responde
//     GraphQL (error_subgrafo.go).
package svtenant

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/gorilla/websocket"
	"github.com/wundergraph/cosmo/router/core"
	"github.com/wundergraph/cosmo/router/pkg/authentication"
	"github.com/wundergraph/cosmo/router/pkg/pubsub/datasource"
	natspubsub "github.com/wundergraph/cosmo/router/pkg/pubsub/nats"
)

const (
	moduloID = "svtenant"
	marcador = "_tenant_"
	raizUI   = "ui"
)

// UUID en minúsculas (ADR-012): nunca trae '.', '*' ni '>'.
var reTenant = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

func init() {
	core.RegisterModule(&Modulo{})
}

// Modulo se configura en modules.svtenant. Los tres valores son obligatorios: sin
// ellos el router no arranca.
type Modulo struct {
	// Texto ("5s"): Cosmo decodifica esta sección sin convertir duraciones.
	TimeoutGlobal string `mapstructure:"timeout_global"`
	// Bytes de un mensaje WebSocket del cliente, sumando sus fragmentos.
	MaxMensajeWS int64 `mapstructure:"max_mensaje_ws"`
	// Alias de una operación, anidados incluidos.
	MaxAlias int `mapstructure:"max_alias"`

	timeout time.Duration
	ahora   func() time.Time
}

// Module implementa core.Module.
func (m *Modulo) Module() core.ModuleInfo {
	return core.ModuleInfo{ID: moduloID, Priority: 1, New: func() core.Module { return &Modulo{} }}
}

// Provision implementa core.Provisioner.
func (m *Modulo) Provision(_ *core.ModuleContext) error {
	d, err := time.ParseDuration(m.TimeoutGlobal)
	if err != nil {
		return fmt.Errorf("svtenant.timeout_global: %w", err)
	}
	if d <= 0 || m.MaxMensajeWS <= 0 || m.MaxAlias <= 0 {
		return errors.New("svtenant: timeout_global, max_mensaje_ws y max_alias deben ser mayores que 0")
	}
	m.timeout, m.ahora = d, time.Now
	return nil
}

// RouterOnRequest implementa core.RouterOnRequestHandler.
func (m *Modulo) RouterOnRequest(ctx core.RequestContext, next http.Handler) {
	w, r := ctx.ResponseWriter(), ctx.Request()
	esWS := websocket.IsWebSocketUpgrade(r)
	// Una consulta por GET va en la URL: no cuenta para los 64 KB de Traefik y queda en los logs.
	if metodo := metodoAdmitido(esWS); r.Method != metodo {
		w.Header().Set("Allow", metodo)
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
		return
	}
	if esWS {
		// Sin deadline: una suscripción vive más que una petición.
		next.ServeHTTP(&escritorWS{ResponseWriter: w, max: m.MaxMensajeWS}, r)
		return
	}
	c, cancel := context.WithTimeout(r.Context(), m.timeout)
	defer cancel()
	next.ServeHTTP(w, r.WithContext(c))
}

func metodoAdmitido(esWS bool) string {
	if esWS {
		return http.MethodGet
	}
	return http.MethodPost
}

// SubscriptionOnCreate implementa core.SubscriptionOnCreateHandler.
func (m *Modulo) SubscriptionOnCreate(ctx core.SubscriptionOnCreateHandlerContext) error {
	cfg, ok := ctx.SubscriptionEventConfiguration().(*natspubsub.SubscriptionEventConfiguration)
	if !ok {
		// Otro proveedor no pasaría por el reemplazo del tenant.
		return &core.StreamHandlerError{Message: "suscripción no admitida"}
	}
	if !m.vigente(ctx.Authentication()) {
		return &core.StreamHandlerError{Message: errTokenVencido.Error()}
	}
	tenant, err := tenantDe(ctx.Authentication())
	if err != nil {
		return &core.StreamHandlerError{Message: "no autorizado: " + err.Error()}
	}
	subjects, err := conTenant(cfg.Subjects, tenant)
	if err != nil {
		return &core.StreamHandlerError{Message: err.Error()}
	}
	cfg.Subjects = subjects
	return nil
}

// OnReceiveEvents implementa core.StreamReceiveEventHandler: segunda barrera, porque en exp
// se cierra la conexión entera (expiracion_ws.go).
func (m *Modulo) OnReceiveEvents(ctx core.StreamReceiveEventHandlerContext, eventos datasource.StreamEvents) (datasource.StreamEvents, error) {
	if !m.vigente(ctx.Authentication()) {
		return datasource.StreamEvents{}, &core.StreamHandlerError{Message: errTokenVencido.Error()}
	}
	return eventos, nil
}

func (m *Modulo) vigente(a authentication.Authentication) bool {
	if a == nil {
		return false
	}
	exp, ok := a.Claims()["exp"].(float64)
	return ok && m.ahora().Before(time.Unix(int64(exp), 0))
}

// tenantDe devuelve la única clave del claim objeto `tenant` (02 design §2.1, R54).
func tenantDe(a authentication.Authentication) (string, error) {
	if a == nil {
		return "", errors.New("sin autenticación")
	}
	obj, ok := a.Claims()["tenant"].(map[string]any)
	if !ok || len(obj) != 1 {
		return "", errors.New("el token no tiene exactamente un tenant")
	}
	for id := range obj {
		if reTenant.MatchString(id) {
			return id, nil
		}
	}
	return "", errors.New("tenant no válido")
}

// conTenant exige la forma ui._tenant_.<resto> y pone el tenant. Los segmentos del
// resto pueden venir de un argumento: no admite comodines, vacíos ni otro marcador.
func conTenant(subjects []string, tenant string) ([]string, error) {
	if len(subjects) == 0 {
		return nil, errors.New("suscripción sin subject")
	}
	out := make([]string, 0, len(subjects))
	for _, s := range subjects {
		segs := strings.Split(s, ".")
		if len(segs) < 3 || segs[0] != raizUI || segs[1] != marcador {
			return nil, errors.New("suscripción sin tenant en el subject")
		}
		for _, seg := range segs[2:] {
			if seg == "" || seg == marcador || strings.ContainsAny(seg, "*> \t\r\n") {
				return nil, errors.New("argumento no válido")
			}
		}
		segs[1] = tenant
		out = append(out, strings.Join(segs, "."))
	}
	return out, nil
}

var (
	_ core.Provisioner                 = (*Modulo)(nil)
	_ core.RouterOnRequestHandler      = (*Modulo)(nil)
	_ core.SubscriptionOnCreateHandler = (*Modulo)(nil)
	_ core.StreamReceiveEventHandler   = (*Modulo)(nil)
)
