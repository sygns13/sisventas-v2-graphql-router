// Router del spike T1: Cosmo Router 0.386.0 + módulo svtenant. Código de spike, no de producción.
package main

import (
	routercmd "github.com/wundergraph/cosmo/router/cmd"

	_ "sisventas/graphql-router/spike/router/svtenant"
)

func main() {
	routercmd.Main()
}
