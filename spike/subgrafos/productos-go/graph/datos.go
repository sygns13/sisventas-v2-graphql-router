package graph

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"

	"sisventas/graphql-router/spike/productos/graph/model"
)

type claveAuth struct{}

// ConAuth guarda la cabecera Authorization que propagó el router.
func ConAuth(ctx context.Context, h string) context.Context {
	return context.WithValue(ctx, claveAuth{}, h)
}

// payloadSinVerificar decodifica el JWT SIN verificar la firma: solo para mostrar la propagación en el
// spike. Un subgrafo real verifica con libs-go/auth (ADR-019).
func payloadSinVerificar(ctx context.Context) map[string]any {
	h, _ := ctx.Value(claveAuth{}).(string)
	partes := strings.Split(strings.TrimPrefix(h, "Bearer "), ".")
	if len(partes) != 3 {
		return nil
	}
	b, err := base64.RawURLEncoding.DecodeString(partes[1])
	if err != nil {
		return nil
	}
	var p map[string]any
	if json.Unmarshal(b, &p) != nil {
		return nil
	}
	return p
}

var raiz = &model.Categoria{ID: "c0", Nombre: "Raíz"}

func init() { raiz.Padre = raiz } // recursiva: permite consultas tan profundas como se quiera

var productos = func() []*model.Producto {
	out := make([]*model.Producto, 0, 50)
	for i := 1; i <= 50; i++ {
		out = append(out, &model.Producto{ID: fmt.Sprintf("p%d", i), Nombre: fmt.Sprintf("Producto %02d", i), Categoria: raiz})
	}
	return out
}()

func buscarPorID(id string) *model.Producto {
	for _, p := range productos {
		if p.ID == id {
			return p
		}
	}
	return nil
}
