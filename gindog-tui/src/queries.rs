//! Named-query operations — mirrors migrations.rs for the query runner.
//!
//! Queries live in `.gindog/queries/<name>.sql`. The server exposes them
//! via `GET /queries` (list) and `GET /queries/{name}` (full def + SQL).

use crate::client::{api::NamedQueryContent, Client};

/// One named query as stored in the TUI's App state.
#[derive(Debug, Clone)]
pub struct NamedQuery {
    pub name: String,
    pub description: String,
    pub params: Vec<NamedQueryParam>,
    pub sql: String,
}

/// One @param declared in a query file's header comment.
#[derive(Debug, Clone)]
pub struct NamedQueryParam {
    pub name: String,
    pub type_hint: String,
    pub description: String,
}

impl From<NamedQueryContent> for NamedQuery {
    fn from(c: NamedQueryContent) -> Self {
        Self {
            name: c.name,
            description: c.description,
            params: c
                .params
                .into_iter()
                .map(|p| NamedQueryParam {
                    name: p.name,
                    type_hint: p.type_hint,
                    description: p.description,
                })
                .collect(),
            sql: c.sql,
        }
    }
}

/// Fetch all named queries (with SQL) from the server.
pub fn discover_queries(client: &Client) -> Result<Vec<NamedQuery>, String> {
    let summaries = client
        .list_queries()
        .map_err(|e| format!("{e:#}"))?;

    let mut out = Vec::with_capacity(summaries.len());
    for s in summaries {
        match client.get_query(&s.name) {
            Ok(content) => out.push(NamedQuery::from(content)),
            Err(e) => return Err(format!("load query {}: {e:#}", s.name)),
        }
    }
    Ok(out)
}
