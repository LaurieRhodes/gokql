//! Reads a gokql.yaml file as a list of databases to show.
//!
//! The file is gokql's own configuration format: `cluster:` names the
//! cluster, `databases:` lists its databases and `clusters:` lists other
//! clusters by their primary database. When the file sits in a database
//! directory, that directory is the cluster's primary database.

use std::path::{Path, PathBuf};
use yaml_rust2::{Yaml, YamlLoader};

pub struct Entry {
    pub name: String,
    pub path: PathBuf,
    pub read_only: bool,
    /// The cluster this database is shown under.
    pub cluster: String,
}

/// True when the directory holds gokql extent files.
pub fn is_database(dir: &Path) -> bool {
    std::fs::read_dir(dir).map(|entries| entries.flatten().any(|e| e.path().extension().is_some_and(|x| x == "vtx"))).unwrap_or(false)
}

fn dir_name(p: &Path) -> String {
    p.file_name().map(|n| n.to_string_lossy().to_string()).unwrap_or_else(|| p.display().to_string())
}

pub fn load(file: &Path) -> Result<Vec<Entry>, String> {
    let text = std::fs::read_to_string(file).map_err(|e| format!("{}: {e}", file.display()))?;
    let docs = YamlLoader::load_from_str(&text).map_err(|e| format!("{}: {e}", file.display()))?;
    let doc = docs.first().cloned().unwrap_or(Yaml::Null);
    let base = file.parent().unwrap_or(Path::new(".")).to_path_buf();
    let all_read_only = doc["readonly"].as_bool().unwrap_or(false);
    let cluster = doc["cluster"].as_str().map(str::to_string).unwrap_or_else(|| dir_name(&base));
    let resolve = |p: &str| {
        let p = PathBuf::from(p);
        let p = if p.is_absolute() { p } else { base.join(p) };
        std::fs::canonicalize(&p).unwrap_or(p)
    };
    let mut out = vec![];
    if is_database(&base) {
        let base = std::fs::canonicalize(&base).unwrap_or(base.clone());
        out.push(Entry { name: dir_name(&base), path: base, read_only: all_read_only, cluster: cluster.clone() });
    }
    let mut list = |key: &str, own_cluster: bool| {
        for d in doc[key].as_vec().map(Vec::as_slice).unwrap_or(&[]) {
            let (Some(name), Some(path)) = (d["name"].as_str(), d["path"].as_str()) else { continue };
            out.push(Entry {
                name: if own_cluster { name.to_string() } else { dir_name(&resolve(path)) },
                path: resolve(path),
                read_only: all_read_only || d["readonly"].as_bool().unwrap_or(false),
                cluster: if own_cluster { cluster.clone() } else { name.to_string() },
            });
        }
    };
    list("databases", true);
    list("clusters", false);
    if out.is_empty() {
        return Err(format!("{} lists no databases", file.display()));
    }
    Ok(out)
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn reads_a_cluster_file() {
        let dir = std::env::temp_dir().join(format!("gokql-ui-config-test-{}", std::process::id()));
        let _ = std::fs::remove_dir_all(&dir);
        std::fs::create_dir_all(dir.join("project")).unwrap();
        std::fs::create_dir_all(dir.join("catalogue")).unwrap();
        std::fs::write(dir.join("project").join("T_1.vtx"), b"").unwrap();
        let file = dir.join("project").join("gokql.yaml");
        std::fs::write(&file, "cluster: research\ndatabases:\n  - name: catalogue\n    path: ../catalogue\n    readonly: true\nclusters:\n  - name: archive\n    path: /data/old\n").unwrap();
        let entries = load(&file).unwrap();
        let got: Vec<(String, String, bool)> = entries.iter().map(|e| (e.cluster.clone(), e.name.clone(), e.read_only)).collect();
        assert_eq!(got, vec![("research".into(), "project".into(), false), ("research".into(), "catalogue".into(), true), ("archive".into(), "old".into(), false)]);
        assert!(entries[1].path.ends_with("catalogue"));
        let _ = std::fs::remove_dir_all(&dir);
    }
}
