//! Subgrafo de juguete "existencias" (Rust, async-graphql, federación v2) del spike 13 T1.
//! - Extiende `Producto @key(id)` con `existencias`, resuelto por lotes con DataLoader (GQL-R2).
//! - Es dueño de `VentaResultado @key(id)`, que el router completa tras un evento EDFS.
//! - `GET /conteo` expone peticiones y tamaños de lote para la evidencia de batching.
//! No es código de producción.
use std::collections::HashMap;
use std::sync::{Arc, Mutex};

use async_graphql::dataloader::{DataLoader, Loader};
use async_graphql::{Context, EmptyMutation, EmptySubscription, ID, Object, Schema, SimpleObject};
use async_graphql_axum::{GraphQLRequest, GraphQLResponse};
use axum::extract::State;
use axum::http::HeaderMap;
use axum::routing::{get, post};
use axum::{Json, Router};
use base64::Engine;

#[derive(Default)]
struct Conteo {
    peticiones: u64,
    lotes: Vec<usize>,
}
type Compartido = Arc<Mutex<Conteo>>;

struct CargadorExistencias(Compartido);

impl Loader<String> for CargadorExistencias {
    type Value = i32;
    type Error = Arc<String>;
    async fn load(&self, ids: &[String]) -> Result<HashMap<String, i32>, Self::Error> {
        self.0.lock().unwrap().lotes.push(ids.len());
        Ok(ids
            .iter()
            .map(|id| (id.clone(), id.trim_start_matches('p').parse::<i32>().unwrap_or(0) * 10))
            .collect())
    }
}

struct Producto {
    id: ID,
}

#[Object]
impl Producto {
    async fn id(&self) -> &ID {
        &self.id
    }
    async fn existencias(&self, ctx: &Context<'_>) -> async_graphql::Result<i32> {
        let dl = ctx.data_unchecked::<DataLoader<CargadorExistencias>>();
        Ok(dl.load_one(self.id.to_string()).await?.unwrap_or(0))
    }
}

/// Token que propagó el router (solo para mostrar qué recibe el subgrafo; SIN verificar firma).
struct Token(Option<String>);

#[derive(SimpleObject)]
struct VentaResultado {
    id: ID,
    estado: String,
    /// tenant del token con el que el router pidió la entidad (evidencia: el subgrafo puede autorizar).
    tenant_visto: Option<String>,
}

fn tenant_sin_verificar(tok: &Option<String>) -> Option<String> {
    let t = tok.as_ref()?.strip_prefix("Bearer ")?;
    let p = t.split('.').nth(1)?;
    let b = base64::engine::general_purpose::URL_SAFE_NO_PAD.decode(p).ok()?;
    let v: serde_json::Value = serde_json::from_slice(&b).ok()?;
    let obj = v.get("tenant")?.as_object()?;
    if obj.len() == 1 { obj.keys().next().cloned() } else { None }
}

struct Query;

#[Object]
impl Query {
    /// Campo raíz mínimo del subgrafo.
    async fn almacenes(&self) -> Vec<String> {
        vec!["principal".into()]
    }
    #[graphql(entity)]
    async fn producto_por_id(&self, id: ID) -> Producto {
        Producto { id }
    }
    #[graphql(entity)]
    async fn venta_resultado_por_id(&self, ctx: &Context<'_>, id: ID) -> VentaResultado {
        let tok = ctx.data_unchecked::<Token>();
        VentaResultado { id, estado: "CONFIRMADA".into(), tenant_visto: tenant_sin_verificar(&tok.0) }
    }
}

type Esquema = Schema<Query, EmptyMutation, EmptySubscription>;

#[derive(Clone)]
struct App {
    esquema: Esquema,
    conteo: Compartido,
}

async fn graphql(State(app): State<App>, headers: HeaderMap, req: GraphQLRequest) -> GraphQLResponse {
    app.conteo.lock().unwrap().peticiones += 1;
    let tok = headers.get("authorization").and_then(|v| v.to_str().ok()).map(String::from);
    // DataLoader por petición: los lotes no se mezclan entre usuarios (ni entre tenants).
    let dl = DataLoader::new(CargadorExistencias(app.conteo.clone()), tokio::spawn);
    app.esquema.execute(req.into_inner().data(Token(tok)).data(dl)).await.into()
}

async fn conteo(State(app): State<App>) -> Json<serde_json::Value> {
    let c = app.conteo.lock().unwrap();
    Json(serde_json::json!({ "peticiones": c.peticiones, "lotes": c.lotes }))
}

async fn reiniciar(State(app): State<App>) -> &'static str {
    *app.conteo.lock().unwrap() = Conteo::default();
    "ok"
}

#[tokio::main]
async fn main() {
    let esquema = Schema::build(Query, EmptyMutation, EmptySubscription).enable_federation().finish();
    if std::env::args().any(|a| a == "--sdl") {
        print!("{}", esquema.sdl_with_options(async_graphql::SDLExportOptions::new().federation()));
        return;
    }
    let app = App { esquema, conteo: Compartido::default() };
    let rutas = Router::new()
        .route("/graphql", post(graphql))
        .route("/conteo", get(conteo))
        .route("/conteo/reiniciar", post(reiniciar))
        .route("/health", get(|| async { "ok" }))
        .with_state(app);
    let l = tokio::net::TcpListener::bind("0.0.0.0:8080").await.unwrap();
    axum::serve(l, rutas)
        .with_graceful_shutdown(async {
            let _ = tokio::signal::ctrl_c().await;
        })
        .await
        .unwrap();
}
