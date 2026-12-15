// Package svtenant es el módulo personalizado del router del spike T1 (design §3, punto d).
//
// Problema: las plantillas de subject de EDFS solo admiten {{ args.x }} (composition
// EDFS_ARGS_REGEXP); no pueden leer claims. El tenant debe salir del token, nunca de un argumento.
//
// Solución verificada aquí:
//
//   - SubscriptionOnCreate (hook EXPERIMENTAL de Cosmo Streams, router 0.386.0): antes de crear el
//     trigger, reemplaza el segmento literal "_tenant_" de cada subject por el tenant_id del token
//     (la ÚNICA clave del claim objeto `tenant`, 02 design §2.1). Falla cerrado: sin tenant único,
//     tenant con caracteres no válidos o subject `ui.` sin "_tenant_" → la suscripción se rechaza.
//     Rechaza también los segmentos comodín ('*', '>') que llegarían por un argumento
//     (p. ej. ventaId: "*"), para que nadie se suscriba a todas las ventas de su tenant.
//
//   - OnReceiveEvents: si el token de la conexión ya expiró, devuelve error y el router cierra la
//     suscripción (H-GQL-02: cerrar al expirar). La renovación es reconectar con un token nuevo.
//
//   - RouterOnRequest: deadline global por petición (H-GQL-03: 5 s), que el router no trae de
//     fábrica (solo request_timeout por subgrafo en traffic_shaping).
//
// Código de spike: no es de producción.
package svtenant

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/wundergraph/cosmo/router/core"
	"github.com/wundergraph/cosmo/router/pkg/authentication"
	"github.com/wundergraph/cosmo/router/pkg/pubsub/datasource"
	natspubsub "github.com/wundergraph/cosmo/router/pkg/pubsub/nats"
)

const (
	moduloID    = "svtenant"
	marcador    = "_tenant_"
	prefijoUI   = "ui."
	claimTenant = "tenant"
)

// UUID (ADR-012: UUIDv7 en minúsculas). Solo hex y guiones: nunca '.', '*' ni '>' en el subject.
var reTenant = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

func init() {
	core.RegisterModule(&Modulo{})
}

// Modulo implementa los hooks de suscripción.
type Modulo struct {
	// CerrarAlExpirar activa el cierre de suscripciones con token expirado (config: modules.svtenant).
	CerrarAlExpirar bool `mapstructure:"cerrar_al_expirar"`
	// TimeoutGlobal: deadline de cada petición HTTP (0 = sin deadline). Config: modules.svtenant.timeout_global.
	// Texto ("5s"): el router decodifica la config de módulos con mapstructure.Decode, sin hook de duraciones.
	TimeoutGlobal string `mapstructure:"timeout_global"`
	timeout       time.Duration
}

func (m *Modulo) Provision(_ *core.ModuleContext) error {
	if m.TimeoutGlobal == "" {
		return nil
	}
	d, err := time.ParseDuration(m.TimeoutGlobal)
	if err != nil {
		return fmt.Errorf("svtenant.timeout_global: %w", err)
	}
	m.timeout = d
	return nil
}

func (m *Modulo) Module() core.ModuleInfo {
	return core.ModuleInfo{ID: moduloID, Priority: 1, New: func() core.Module { return &Modulo{} }}
}

// TenantDe devuelve el tenant_id del token: la única clave del objeto `tenant`.
func TenantDe(a authentication.Authentication) (string, error) {
	if a == nil {
		return "", errors.New("sin autenticación")
	}
	obj, ok := a.Claims()[claimTenant].(map[string]any)
	if !ok || len(obj) != 1 {
		return "", errors.New("el token no tiene exactamente un tenant")
	}
	for k := range obj {
		if !reTenant.MatchString(k) {
			return "", errors.New("tenant_id no válido")
		}
		return k, nil
	}
	return "", errors.New("sin tenant")
}

// ReescribirSubjects reemplaza el marcador por el tenant. Exportada para la prueba unitaria.
func ReescribirSubjects(subjects []string, tenant string) ([]string, error) {
	out := make([]string, 0, len(subjects))
	for _, s := range subjects {
		segs := strings.Split(s, ".")
		n := 0
		for i, seg := range segs {
			if seg == marcador {
				segs[i] = tenant
				n++
			}
		}
		if strings.HasPrefix(s, prefijoUI) && n != 1 {
			return nil, fmt.Errorf("subject %q: se espera exactamente un segmento %s", s, marcador)
		}
		for _, seg := range segs {
			if seg == "*" || seg == ">" {
				return nil, fmt.Errorf("subject %q: comodín no permitido", s)
			}
		}
		out = append(out, strings.Join(segs, "."))
	}
	return out, nil
}

func (m *Modulo) SubscriptionOnCreate(ctx core.SubscriptionOnCreateHandlerContext) error {
	cfg, ok := ctx.SubscriptionEventConfiguration().(*natspubsub.SubscriptionEventConfiguration)
	if !ok {
		return nil // no es NATS (o es una suscripción servida por subgrafo)
	}
	tenant, err := TenantDe(ctx.Authentication())
	if err != nil {
		return &core.StreamHandlerError{Message: "no autorizado: " + err.Error()}
	}
	subs, err := ReescribirSubjects(cfg.Subjects, tenant)
	if err != nil {
		return &core.StreamHandlerError{Message: err.Error()}
	}
	cfg.Subjects = subs
	ctx.Logger().Debug("svtenant: subjects reescritos")
	return nil
}

func (m *Modulo) OnReceiveEvents(ctx core.StreamReceiveEventHandlerContext, events datasource.StreamEvents) (datasource.StreamEvents, error) {
	if !m.CerrarAlExpirar {
		return events, nil
	}
	if a := ctx.Authentication(); a != nil {
		if exp, ok := a.Claims()["exp"].(float64); ok && time.Now().After(time.Unix(int64(exp), 0)) {
			return datasource.StreamEvents{}, &core.StreamHandlerError{Message: "token expirado"}
		}
	}
	return events, nil
}

func (m *Modulo) RouterOnRequest(ctx core.RequestContext, next http.Handler) {
	if m.timeout <= 0 {
		next.ServeHTTP(ctx.ResponseWriter(), ctx.Request())
		return
	}
	c, cancel := context.WithTimeout(ctx.Request().Context(), m.timeout)
	defer cancel()
	next.ServeHTTP(ctx.ResponseWriter(), ctx.Request().WithContext(c))
}

var (
	_ core.Provisioner                 = (*Modulo)(nil)
	_ core.RouterOnRequestHandler      = (*Modulo)(nil)
	_ core.SubscriptionOnCreateHandler = (*Modulo)(nil)
	_ core.StreamReceiveEventHandler   = (*Modulo)(nil)
)
