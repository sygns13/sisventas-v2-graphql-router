package svtenant

import (
	"bytes"
	"encoding/json"
	"io"
	"mime"
	"net/http"

	"go.uber.org/zap"

	"github.com/wundergraph/cosmo/router/core"
)

// Cosmo pone default_extension_code solo a los errores GraphQL del subgrafo. Un corte
// por tiempo, un subgrafo caído o una respuesta que no es GraphQL salen sin
// extensions.code, que H-GQL-05 exige. Aquí se cambian por un error GraphQL.
const errorSubgrafo = `{"data":null,"errors":[{"message":"El servicio no está disponible.","extensions":{"code":"DOWNSTREAM_SERVICE_ERROR"}}]}`

// OnOriginResponse implementa core.EnginePostOriginHandler. nil = respuesta sin cambios.
func (m *Modulo) OnOriginResponse(resp *http.Response, ctx core.RequestContext) *http.Response {
	estado := http.StatusBadGateway
	if resp != nil {
		if esGraphQL(resp) {
			return nil
		}
		estado = resp.StatusCode
		_ = resp.Body.Close()
	}
	// La causa solo queda en el log. Está en SendError: ctx.Error() aún no la tiene.
	var causa error
	if c, ok := ctx.(core.ModuleRequestContext); ok {
		causa = c.SendError()
	}
	ctx.Logger().Error("subgrafo sin respuesta GraphQL", zap.Int("estado", estado), zap.Error(causa))
	return respuestaJSON(estado, errorSubgrafo)
}

// esGraphQL: exige un objeto con `data` o `errors`, sea cual sea el estado; sin ellos Cosmo
// responde sin código y con el nombre del subgrafo. application/problem+json (los 401 y 503
// de los servicios) no lo es. Con un estado de error exige `errors`: Cosmo solo mostraría el
// estado. Lee el cuerpo entero, como hará Cosmo, y lo repone.
func esGraphQL(resp *http.Response) bool {
	tipo, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if err != nil || (tipo != "application/json" && tipo != "application/graphql-response+json") {
		return false
	}
	cuerpo, err := io.ReadAll(resp.Body)
	if err != nil {
		return false
	}
	_ = resp.Body.Close()
	resp.Body = io.NopCloser(bytes.NewReader(cuerpo))
	var g struct {
		Data   json.RawMessage   `json:"data"`
		Errors []json.RawMessage `json:"errors"`
	}
	if json.Unmarshal(cuerpo, &g) != nil {
		return false
	}
	conDatos := len(g.Data) > 0 && string(g.Data) != "null"
	return len(g.Errors) > 0 || (conDatos && resp.StatusCode >= 200 && resp.StatusCode < 300)
}

var _ core.EnginePostOriginHandler = (*Modulo)(nil)
