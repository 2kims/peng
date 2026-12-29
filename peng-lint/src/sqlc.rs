//! Reading an sqlc config (`sqlc.yaml`, `sqlc.yml` or `sqlc.json`), for
//! `--sqlc`: each entry's engine, schema paths and query paths.
//!
//! Version 2 lists entries under `sql:`; version 1 under `packages:`
//! (where a missing engine means postgresql). `schema` and `queries` are a
//! path or a list of paths, relative to the config file's directory.

use std::path::{Path, PathBuf};

use yaml_rust2::{Yaml, YamlLoader};

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Entry {
    /// sqlc's engine name: `sqlite`, `postgresql`, `mysql`.
    pub engine: String,
    pub schema: Vec<PathBuf>,
    pub queries: Vec<PathBuf>,
}

pub fn load(path: &Path) -> Result<Vec<Entry>, String> {
    let text = std::fs::read_to_string(path)
        .map_err(|e| format!("sqlc config {}: {e}", path.display()))?;
    let bad = |msg: String| format!("sqlc config {}: {msg}", path.display());
    // JSON is YAML, so one parser reads both.
    let docs = YamlLoader::load_from_str(&text).map_err(|e| bad(e.to_string()))?;
    let doc = docs.into_iter().next().ok_or_else(|| bad("empty".into()))?;
    let base = path.parent().unwrap_or(Path::new("."));
    let (list, default_engine) = if let Yaml::Array(a) = &doc["sql"] {
        (a.clone(), None)
    } else if let Yaml::Array(a) = &doc["packages"] {
        (a.clone(), Some("postgresql"))
    } else {
        return Err(bad(
            "no `sql` (version 2) or `packages` (version 1) list".into()
        ));
    };
    let paths = |v: &Yaml, key: &str, i: usize| -> Result<Vec<PathBuf>, String> {
        let items: Vec<&str> = match v {
            Yaml::String(s) => vec![s.as_str()],
            Yaml::Array(a) => a
                .iter()
                .map(|x| {
                    x.as_str()
                        .ok_or_else(|| bad(format!("entry {}: `{key}` must list paths", i + 1)))
                })
                .collect::<Result<_, _>>()?,
            Yaml::BadValue => Vec::new(),
            _ => {
                return Err(bad(format!(
                    "entry {}: `{key}` must be a path or a list of paths",
                    i + 1
                )));
            }
        };
        Ok(items.into_iter().map(|p| base.join(p)).collect())
    };
    list.iter()
        .enumerate()
        .map(|(i, e)| {
            let engine = e["engine"]
                .as_str()
                .or(default_engine)
                .ok_or_else(|| bad(format!("entry {} has no engine", i + 1)))?
                .to_owned();
            Ok(Entry {
                engine,
                schema: paths(&e["schema"], "schema", i)?,
                queries: paths(&e["queries"], "queries", i)?,
            })
        })
        .collect()
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn version_2_yaml_and_json_and_version_1() {
        let t = tempfile::tempdir().unwrap();
        let y = t.path().join("sqlc.yaml");
        std::fs::write(
            &y,
            "version: '2'\nplugins: []\nsql:\n  - engine: sqlite\n    schema: db/migrations\n    queries: [db/queries, db/more.sql]\n    codegen: [{ out: gen }]\n  - engine: postgresql\n    schema:\n      - pg/schema.sql\n    queries: pg/q\n",
        )
        .unwrap();
        let e = load(&y).unwrap();
        assert_eq!(e.len(), 2);
        assert_eq!(e[0].engine, "sqlite");
        assert_eq!(e[0].schema, [t.path().join("db/migrations")]);
        assert_eq!(
            e[0].queries,
            [t.path().join("db/queries"), t.path().join("db/more.sql")]
        );
        assert_eq!(e[1].engine, "postgresql");

        let j = t.path().join("sqlc.json");
        std::fs::write(&j, r#"{"version": "2", "sql": [{"engine": "sqlite", "schema": "s.sql", "queries": "q.sql"}]}"#).unwrap();
        assert_eq!(load(&j).unwrap()[0].queries, [t.path().join("q.sql")]);

        let v1 = t.path().join("v1.yaml");
        std::fs::write(&v1, "version: '1'\npackages:\n  - name: db\n    path: gen\n    schema: schema.sql\n    queries: query.sql\n").unwrap();
        assert_eq!(load(&v1).unwrap()[0].engine, "postgresql");
    }

    #[test]
    fn errors() {
        let t = tempfile::tempdir().unwrap();
        let p = t.path().join("sqlc.yaml");
        for body in [
            "version: '2'\n",
            "sql:\n  - schema: s.sql\n",
            "sql: [{engine: sqlite, schema: 3}]\n",
            "sql: [\n",
        ] {
            std::fs::write(&p, body).unwrap();
            assert!(load(&p).is_err(), "{body}");
        }
    }
}
