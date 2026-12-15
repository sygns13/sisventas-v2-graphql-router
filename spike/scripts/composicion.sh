#!/bin/sh
# Spike 13 T1 (b): composición OFFLINE con wgc (sin control plane) + diff con graphql-inspector.
# Corre en node:22.24.0-alpine con spike/ montado en /spike. Salida: grafo/supergrafo.json y tmp/composicion/.
set -eu
# wgc consulta actualizaciones por red y puede enviar telemetría: ambas apagadas (composición reproducible, offline)
export DISABLE_UPDATE_CHECK=true COSMO_TELEMETRY_DISABLED=true
WGC="npx -y wgc@0.136.6"
INSPECTOR="npx -y @graphql-inspector/cli@8.0.1"
cd /spike
T=tmp/composicion
rm -rf "$T" && mkdir -p "$T"

echo "== wgc router compose (grafo actual)"
(cd grafo && $WGC router compose -i graph.yaml -o supergrafo.json)

esquema() { node -e 'process.stdout.write(JSON.parse(require("fs").readFileSync(process.argv[1])).engineConfig.graphqlSchema)' "$1"; }

variante() { # $1 = nombre, $2 = expresión sed sobre productos.graphql
  mkdir -p "$T/$1"
  cp grafo/*.graphql grafo/graph.yaml "$T/$1/"
  sed -i "$2" "$T/$1/productos.graphql"
  (cd "$T/$1" && $WGC router compose -i graph.yaml -o supergrafo.json)
  esquema "$T/$1/supergrafo.json" > "$T/$1.graphql"
}
esquema grafo/supergrafo.json > "$T/base.graphql"
echo "== variante compatible (campo nuevo opcional)"
variante compatible 's/^  nombre: String!$/  nombre: String!\n  sku: String/'
echo "== variante incompatible (se elimina Producto.nombre)"
variante incompatible '/^  nombre: String!$/d'

echo "== composición inválida (dos subgrafos dueños de Producto.nombre con tipos distintos) → debe fallar"
mkdir -p "$T/invalida" && cp grafo/*.graphql grafo/graph.yaml "$T/invalida/"
# el SDL de async-graphql usa tabuladores
sed -i 's/^\([[:space:]]*\)existencias: Int!$/&\n\1nombre: Int!/' "$T/invalida/existencias.graphql"
grep -q "nombre: Int!" "$T/invalida/existencias.graphql"
if (cd "$T/invalida" && $WGC router compose -i graph.yaml -o supergrafo.json) > "$T/invalida.log" 2>&1; then
  echo "FALLO: la composición inválida no falló"; exit 1
fi
echo "OK: composición inválida rechazada:"; grep -i -m3 "error\|incompatible\|must" "$T/invalida.log" || true

echo "== graphql-inspector diff base → compatible (debe pasar)"
$INSPECTOR diff "$T/base.graphql" "$T/compatible.graphql"
echo "== graphql-inspector diff base → incompatible (debe fallar)"
if $INSPECTOR diff "$T/base.graphql" "$T/incompatible.graphql"; then
  echo "FALLO: el cambio incompatible no fue detectado"; exit 1
fi
echo "OK: cambio incompatible detectado"

echo "== eliminar un campo ya @deprecated (H-GQL-01): pasa con la regla suppressRemovalOfDeprecatedField"
variante deprecada 's/^  nombre: String!$/  nombre: String! @deprecated(reason: "usar sku")/'
$INSPECTOR diff "$T/deprecada.graphql" "$T/incompatible.graphql" --rule suppressRemovalOfDeprecatedField
echo "== sin la regla, la misma eliminación falla"
if $INSPECTOR diff "$T/deprecada.graphql" "$T/incompatible.graphql"; then
  echo "FALLO: sin la regla debió fallar"; exit 1
fi
echo "COMPOSICION_OK"
