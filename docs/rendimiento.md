# Rendimiento (13-graphql-lectura T6)

Medido el 2027-01-01 con `task e2e`. Las pruebas fallan si se pasa el máximo, también en la CI (R670).

| Requisito | Máximo | Local | CI (GitHub, `ubuntu-latest`) | Prueba |
|---|---|---|---|---|
| GQL-NF2: búsqueda de Nueva venta, p95 de extremo a extremo | 250 ms | **24.1 ms** (med 20.8, máx. 34.4) | **25.3 ms** (med 19.5, máx. 35.8) | `TestE2E_BusquedaNuevaVenta` |
| GQL-NF1: lo que agrega el router a una consulta trivial, p95 | 10 ms | 1.17 ms | 1.01 ms | `TestE2E_Produccion` |
| GQL-NF4: de NATS al WebSocket, p95 | 200 ms | 2.2 ms (T4) | se exige en cada PR | `test/integracion` |
| GQL-NF3: entregas a otro tenant | 0 | 0 de 1 000 eventos (T4) | se exige en cada PR | `test/integracion` |

Local: i9-12900K, Docker Desktop. CI: run 53108074638.

## Cómo se mide GQL-NF2 (R669, R671)

- **Camino:** k6 → Traefik (TLS, rate limit, ForwardAuth) → router → `catalogo`, `precios` e `inventario`.
- **Datos:** 10 000 productos con 2 unidades, precio en una lista del establecimiento, una promoción por categoría y existencias. Van
  directo a las tres bases de la empresa B, con `ANALYZE`, y se borran al terminar.
- **Carga:** 20 búsquedas/s durante 30 s, tras 5 s de calentamiento. 45 textos: palabras con 500 resultados o con 71, con y sin tilde.
- **Cada respuesta** tiene que traer 20 productos con precio, promoción y existencias; una incompleta hace fallar la prueba.
- **Documento:** la operación persistida `NuevaVenta_BuscarProductos` más `existencias`, que la prueba agrega porque la pantalla aún
  no lo pide (`14` T9). Cuesta 1701 de 3000. Cuando el SPA lo pida, la prueba usa su documento tal cual.

## Dónde se va el tiempo

Por subgrafo, en local, desde el router (estimado con los histogramas de Prometheus):

| | med | p95 |
|---|---|---|
| `catalogo` (búsqueda) | 9.5 ms | 14.4 ms |
| `inventario` (existencias) | 5.4 ms | 6.9 ms |
| `precios` (precio y promoción) | 2.8 ms | 5.9 ms |

Una petición a cada subgrafo por búsqueda (702 a cada uno en 702 búsquedas; GQL-R2).

**No cubre:** varias empresas a la vez, carga sostenida ni el VPS. En pre-producción se mide de nuevo (`plan-migracion.md` §6, G4).
