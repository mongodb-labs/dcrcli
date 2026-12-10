# mongo-diagnostic-collector

![Release](https://img.shields.io/github/v/release/mongodb-labs/mongo-diagnostic-collector?label=release)

## Description

**mongo-diagnostic-collector** (**MongoDB Diagnostic Collector**) is a **read-only** tool that copies **diagnostic metadata and files** from a MongoDB deployment so MongoDB Support can review them. Raw server logs may contain query text and application values. It does not change your data, cluster configuration, or running processes.

The **terminal UI is the default**. An optional local **web UI** is available with `mongo-diagnostic-collector web` (opt-in; not started unless you ask).

By default it collects from **one secondary only** (to avoid load on primaries) and gathers the artifacts listed below. You can narrow nodes and/or artifact types interactively or with flags (see [Collection scope](#collection-scope-which-nodes) and [Collection data](#collection-data-which-artifacts)).

## Collection Details (read-only)

mongo-diagnostic-collector is a diagnostic collector. It **reads** cluster metadata and **copies** existing files off the host. It does **not** write to your databases. The server log redaction option controls which values are masked in the exported server logs.

**What it collects** — a short list you can share with change-control:


| Artifact                                 | What it is                                                                                     | How it is collected                                                                                                                                                                                                                                      |
| ---------------------------------------- | ---------------------------------------------------------------------------------------------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| **getMongoData**                         | Snapshot of server, replica-set, database, collection, and index stats                         | Read-only `mongosh` / `mongo` commands; collection stats stop after the [safelimit](#collection-safelimit-max-collections) (default 2500)                                                                                                                |
| **FTDC**                                 | MongoDB diagnostic metrics files (`metrics.*`)                                                 | Local copy or `rsync` over SSH (read of existing files)                                                                                                                                                                                                  |
| **Mongod logs**                          | Existing `mongod` / `mongos` log files (raw or redacted)                                                         | Local copy or SSH. Redaction runs on the database host before transfer. |
| **Commands(List below)**                 | Host and shell helpers below. Included in the default `all` choice (interactive option 1). Select `commands` alone or combine it with other types. |                                                                                                                                                                                                                                                          |
| `df -h`                                  | Host filesystem usage                                                                          | `df` on the node (SSH when the node is remote)                                                                                                                                                                                                           |
| `df -h <dbpath>`                         | Disk usage of the MongoDB data directory                                                       | Same `df`, only on `mongod` (skipped on mongos)                                                                                                                                                                                                          |
| `ulimit -a`                              | Process resource limits on the MongoDB host                                                    | Same host as `df`: on that node if mongo-diagnostic-collector runs there, otherwise SSH                                                                                                                                                                                      |
| `rs.conf()`                              | Replica set configuration                                                                      | Read-only shell helper (`mongod`)                                                                                                                                                                                                                        |
| `rs.status()`                            | Replica set member health and lag                                                              | Read-only shell helper (`mongod`); also present inside getMongoData, written here as a standalone file                                                                                                                                                   |
| `rs.printReplicationInfo()`              | Oplog window                                                                                   | Read-only shell helper (`mongod`)                                                                                                                                                                                                                        |
| `rs.printSecondaryReplicationInfo()`     | Replication lag                                                                                | Read-only shell helper (`mongod`)                                                                                                                                                                                                                        |
| `sh.status()`                            | Sharded-cluster status                                                                         | Read-only shell helper (**mongos only**)                                                                                                                                                                                                                 |
| Time-series collection check             | Time series collections stored on this node (`timeseriesCollectionCheck.txt`)                  | Read-only [`$listCatalog`](https://www.mongodb.com/docs/manual/reference/operator/aggregation/listCatalog/) on **admin**, kept to `system.buckets.*`, on a **data-bearing** `mongod`. See [Reading the migration checks](#reading-the-migration-checks). |
| Unique indexes `formatVersion`           | Whether non-`_id` unique indexes still use a pre-4.2 format (`uniqueIndexes.txt`)              | Read-only [`$collStats`](https://www.mongodb.com/docs/manual/reference/operator/aggregation/collStats/) on a **data-bearing** `mongod`, only for collections that have a non-`_id` unique index. Does not run `validate()`.                              |
| `serverStatus().shardedIndexConsistency` | Index consistency across shards                                                                | Read-only on the **config-server primary** (not mongos)                                                                                                                                                                                                  |


The command outputs (`df`, `ulimit`, `rs.*`, `sh.status` on mongos, the time-series collection check and unique-index `formatVersion` on data-bearing mongods, and `shardedIndexConsistency` on the config primary) are collected for each target node they apply to. They are part of the default `-collect-data=all` choice (interactive option 1). `-collect-data=commands` collects **only** those outputs. Combine `commands` with other types when you want them without collecting everything. Unique-index `formatVersion` runs `$collStats` only on collections that have a non-`_id` unique index. getMongoData, FTDC, and logs can be limited with `-collect-data` (see [Collection data](#collection-data-which-artifacts)).

**Production impact:** the default scope is **one secondary**. Collection is sequential (one node at a time). If any discovered cluster member is unreachable, mongo-diagnostic-collector **stops** instead of adding load to a degraded cluster. Prefer a secondary, and lower `-max-collections` if the catalog is large.

You can inspect every file under `./outputs/` locally before attaching anything to a support case.

## Redacting MongoDB logs

To collect redacted logs using an existing CLI configuration, run:

```sh
./mongo-diagnostic-collector -config mongo-diagnostic-collector.config.json -collect-data=logs -redact-logs
```

**Raw logs are the default unless an administrator requires redaction.** When logs are selected and the CLI choice is unset, the interactive terminal shows `[y/N]`. Press Enter for raw logs or type `y` to redact. An unattended run with the choice unset collects raw logs.

Set `"redact_logs": true` in the run configuration to enable redaction for subsequent CLI runs. In the web UI, start `./mongo-diagnostic-collector web`, select logs, and check **Redact MongoDB logs**. The checkbox starts unchecked unless the administrator policy requires redaction, in which case it is checked and locked.

For example, the following slow-query event contains an application value and a client address.

```json
{"t":{"$date":"2026-01-01T10:00:00Z"},"s":"I","c":"COMMAND","id":51803,"ctx":"conn42","msg":"Slow query","attr":{"command":{"filter":{"email":"patient@example.org"}},"remote":"192.0.2.24:53190","durationMillis":287}}
```

The corresponding line in the redacted archive preserves the timestamp, command structure and duration.

```json
{"t":{"$date":"2026-01-01T10:00:00Z"},"s":"I","c":"COMMAND","id":51803,"ctx":"###","msg":"Slow query","attr":{"command":{"filter":{"email":"###"}},"remote":"###","durationMillis":287}}
```

- **Field names are exported verbatim**, including names that contain PII. Each structured event retains its field order, nested objects, array positions, empty containers and original timestamp. MDC masks scalar values with `"###"`, including values in new or unrecognized fields. Output uses compact JSON.
- **Messages can contain PII.** MDC keeps the literal `Slow query` only for `COMMAND` event `51803` and only when the entire message matches. Other message text and all connection contexts become `"###"`. That verified slow-query event can also retain nonnegative integer values for `docsExamined`, `keysExamined`, `nreturned` and `durationMillis`.
- MDC preserves the numeric event ID and recognized severity and component values. Namespaces, client addresses and command operands are masked. Other artifacts and node directory names can disclose hostnames, namespaces and deployment details.

The collector reads an absolute `systemLog.path` on the database host. It checks the active regular file and numeric or MongoDB timestamp rotations (for example `.1` or `.2026-01-01T10-00-00`), including gzip versions. Inside `logarchive.redacted.tar.gz`, redacted files have generated names such as `log-0001.log` and contain one JSON event per record line. See `summary.json` for omission counts. Blank separators retain their line positions. Unsupported records, including legacy text, and lines larger than 1 MiB are counted as omissions. An unreadable or corrupt rotation is discarded in full. At least one usable record is required to publish an archive. The CLI exits with status 1 if any selected redacted log task is incomplete.

From a node's output directory, inspect the summary and find slow-query events in a log:

```sh
tar -tzf logarchive.redacted.tar.gz
tar -xOzf logarchive.redacted.tar.gz summary.json
tar -xOzf logarchive.redacted.tar.gz log-0001.log | jq -c 'select(.id == 51803)'
```

Use a log member listed by the first command. Filtering by event ID also finds events whose message text was masked.

**Source host requirements.** Install `jq` 1.6 or newer on the host that stores the logs. For SSH collection, the account needs read access to the log directory and files, and a noninteractive PATH with Bash, jq, gzip, stat, head, cat and cut. MDC sends its embedded filter over SSH and archives only the sanitized output. Check availability with `ssh <user>@<host> 'jq --version'`. If redaction cannot run, the selected log task fails. No MDC binary is needed on the database VM.

**Mandatory deployments.** On the collector host, provision `/etc/mongo-diagnostic-collector/policy.json` on Unix or `mongo-diagnostic-collector\policy.json` under the system ProgramData known folder on Windows. Set its contents to:

```json
{"require_log_redaction": true}
```

Restrict write and delete access on the policy directory and file to administrators. The CLI and web server read the policy at startup. Restart the web server after changing it. The presence of the directory activates managed mode. An invalid or missing policy file inside it prevents startup. Omitting `--config` still enforces the policy. Customers may exclude logs. For selected logs an explicit raw request is rejected.

## Collection safelimit (max collections)

getMongoData, the unique-index `formatVersion` check, and the time-series collection check stop after **2500** user collections (or 2500 time-series buckets) by default. That avoids a very large catalog turning into a long, heavy collection run.

If a script hits the cap it still writes what it has and sets `truncated: true` in the JSON (unique-index `allNewFormat` is then false so a partial scan cannot look complete). `rs.*`, `sh.status()`, `df`, and `ulimit` are not collection walks and have no cap.

**To raise or lower the limit** (no rebuild):

```
./<binary-name> -max-collections 10000
```

Or in the config file:

```json
"max_collections": 10000
```

`-max-collections` overrides `max_collections` in the config file. Omit both to keep the default 2500.

## Table of Contents

- [Collection Details (read-only)](#collection-details-read-only)
- [Collection safelimit (max collections)](#collection-safelimit-max-collections)
- [Releases](#releases)
- [Prerequisites](#prerequisites)
- [Usage](#usage)
  - [Config File (recommended)](#config-file-recommended)
  - [Web UI (local and remote browser)](#web-ui-local-and-remote-browser)
  - [Collection scope (which nodes)](#collection-scope-which-nodes)
  - [Collection data (which artifacts)](#collection-data-which-artifacts)
  - [Cluster health pre-check](#cluster-health-pre-check)
- [Output Location](#output-location)
- [Reading the migration checks](#reading-the-migration-checks)
- [Internal Notes](#internal-notes)
- [Build from Source](#build-from-source)
- [License](#license)
- [Disclaimer](#disclaimer)
- [Contributing](#contributing)
- [Security](#security)
- [Feedback / Issues](#feedback--issues)

## Releases

Download the latest prebuilt binaries:

- [https://github.com/mongodb-labs/mongo-diagnostic-collector/releases](https://github.com/mongodb-labs/mongo-diagnostic-collector/releases)

## Prerequisites

For a successful collection, install and check these **before** running mongo-diagnostic-collector.

**On the collector host** (the machine where you run `./mongo-diagnostic-collector`):


| Need                                                                                       | When                                                                                           |
| ------------------------------------------------------------------------------------------ | ---------------------------------------------------------------------------------------------- |
| **mongosh** (preferred) or **mongo** on `PATH`                                             | Always                                                                                         |
| **rsync** on `PATH`                                                                        | Copying **FTDC** or **raw MongoDB logs** from remote nodes       |
| Hostnames of every cluster member resolvable (same names as `rs.status()` / `getShardMap`) | Always                                                                                         |
| TCP to every discovered MongoDB port for the whole run                                     | Always (mongo-diagnostic-collector **aborts** if any member is unreachable)                                        |
| SSH from this machine to each remote MongoDB host                                          | Collecting FTDC or logs from nodes that are not local; remote `df` / `ulimit` use the same SSH |
| Free disk on this filesystem (abort below ~**1.1 GB**; plan `(400 × N) + 1024` **MB**)     | Always                                                                                         |


**On each MongoDB host** (when that node is remote and you collect FTDC or logs):


| Need                                             | When                                                                          |
| ------------------------------------------------ | ----------------------------------------------------------------------------- |
| SSH server reachable from the collector host        | FTDC or logs from that host                                                   |
| SSH user can **read** MongoDB FTDC and log files | FTDC or logs from that host                                                   |
| Bash and `jq` 1.6 or newer on the SSH PATH | Collecting redacted MongoDB logs from this host. See [Redacting MongoDB logs](#redacting-mongodb-logs). |
| `df` on `PATH`                                   | Remote `df -h` / `df -h <dbpath>`                                             |
| `ulimit`                                         | Shell builtin on that host (not on the mongo-diagnostic-collector laptop unless it *is* the node) |


**MongoDB access:**


| Need                                                                                                          | When                                                                                  |
| ------------------------------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------- |
| Database user with `backup`, `readAnyDatabase`, and `clusterMonitor`                                          | Authentication enabled                                                                |
| The **same** user as a **shard-local** user on **each shard replica set** (create once on each shard primary) | Sharded cluster, collecting from shard `mongod`s                                      |
| **`directShardOperations`** on each **shard-local** user (grant on each shard primary) **and** on the **config-server user** (grant through mongos, or on the CSRS primary). mongos does not need it. | MongoDB **8.0+** sharded cluster, if you need **getMongoData on shard `mongod`s and config servers** |


Details:

1. Network Access

- Hostnames of all nodes in the MongoDB cluster must be resolvable from the machine running mongo-diagnostic-collector.
- Use the same hostnames as the cluster configuration (e.g., those shown by rs.status()).
- Allow firewall access from the collector host to MongoDB ports (e.g., 27017, 27018, etc.).
- **Every** discovered node (all `mongod`s, plus `mongos` and config-server members on sharded topologies) must be reachable from the collector host on its listening port for the **whole duration** of the run. mongo-diagnostic-collector probes every member before starting and again before each per-node collection step, and **aborts with exit code 1** if any node is unreachable (see [Cluster health pre-check](#cluster-health-pre-check)).
- When **FTDC** or **mongod logs** are collected from nodes that are not on the collector host, allow SSH from the collector host to those nodes. Remote `df -h` and `ulimit -a` use that same SSH access; mongo-diagnostic-collector does **not** prompt for SSH only to collect those host commands.

1. MongoDB Shell

- Either the **mongo** or **mongosh** shell must be installed on the machine running mongo-diagnostic-collector (mongo-diagnostic-collector prefers **mongosh** when both are on `PATH`).
- **Use the latest mongosh** (current stable). This is **strongly recommended**, especially for **sharded clusters** and whenever mongo-diagnostic-collector must discover node roles (primary vs secondary). Newer mongosh emits reliable JSON for topology and role checks; the legacy **mongo** shell may not parse the same way, which can leave roles unknown and cause secondary-only collection to fail until you use **mongosh** or choose **all-nodes**.
- Quick checks:

```
which mongosh
```

or

```
echo "$PATH"
```

- If authentication is enabled:
  - Use a database user with the appropriate permissions (see “Minimum Required Permissions” in the getMongoData README: [https://github.com/mongodb/support-tools/blob/master/getMongoData/README.md#more-details](https://github.com/mongodb/support-tools/blob/master/getMongoData/README.md#more-details)). The interactive prompt asks for the `backup`, `readAnyDatabase`, and `clusterMonitor` roles.
  - If the password contains special characters (e.g., $, /, ?, #), input them directly without percent encoding.
  - **Sharded clusters (self-managed / SCRAM):** mongo-diagnostic-collector authenticates **directly** to each target `mongod`/`mongos` with the same username and password. A user created **only through mongos** lives on the **config servers**. That user can collect from mongos and CSRS members, but **shard `mongod`s will return** `Authentication failed` unless the same user (same password and roles) also exists as a **shard-local** user on **each shard replica set**. Create it once on each **shard primary** (it replicates to that shard’s secondaries). See [Users in Self-Managed Deployments](https://www.mongodb.com/docs/manual/core/security-users/#shard-local-users) (shard-local vs cluster users). Scope that includes shard members (`all-nodes`, `all-secondaries`, or `one-secondary` when the chosen secondary is a shard member) needs those shard-local users. LDAP/x.509 cluster-wide identities are a different setup.
  - **MongoDB 8.0+ sharded clusters:** starting in 8.0, a shard `mongod` and a config server only accept a [limited set of direct commands](https://www.mongodb.com/docs/manual/reference/supported-shard-direct-commands/). Clients should use **mongos**. getMongoData runs `listDatabases` / `listCollections` / `getIndexes` / `collStats` on the node it connects to. Those commands are not on that list, so the same refusal (`You are connecting to a sharded cluster improperly by connecting directly to a shard`) happens on **shard `mongod`s and on config servers**. Without [`directShardOperations`](https://www.mongodb.com/docs/manual/reference/built-in-roles/#mongodb-authrole-directShardOperations) on the user used for that direct connection, getMongoData fails there. Grant it in both places: on **each shard primary** for the shard-local user (granting it only through mongos does not change the shard-local user), and **through mongos** (or on the CSRS primary) for the config-server user. mongos itself does not need the role. FTDC, logs, and `rs.*` still succeed without it. `directShardOperations` is a **maintenance** role: use it for the collection window, then remove it. Keep `backup` / `readAnyDatabase` / `clusterMonitor`. Replica sets that are **not** sharded are unaffected. Public docs allow a direct-to-shard exception during **replica set → 1-shard conversion**; that exception **ends once a second shard is added**. A cluster that was **always** 1-shard is **not** documented as exempt.

1. Remote FTDC, logs, `df`, and `ulimit` (SSH / rsync)

- Install `rsync` on the collector and source hosts for remote FTDC and raw log collection. The default `all` selection includes FTDC.
- Remote redaction runs `jq` on the database host and streams the result over SSH. Remote host commands also use SSH. Configure SSH authentication for the collection account before an unattended run.
- The SSH user must have read permissions on MongoDB log and FTDC files.
- `df` must exist on each **MongoDB** host (`PATH` on that machine). `ulimit` is a shell builtin on that same host (not on the laptop you run mongo-diagnostic-collector from, unless that laptop *is* the node).
- If SSH daemons on nodes use non-default ports, specify them via SSH config on the collector host.
- If hostnames used on MongoDB nodes are not resolvable, add their IP addresses to /etc/hosts on the collector host.

1. Disk space on the collector host

- Outputs are written under `./outputs/<cluster_name>/` (plus `./outputs/temp/` while a remote node is copied). There is no second cluster-level archive during the run; zip/tar the output directory yourself when you are done.
- **Planning estimate:** leave at least `(400 × N) + 1024` **MB** free on the filesystem where you run mongo-diagnostic-collector, where `N` **is the number of nodes you will collect from** (same count as collection scope — one secondary → `N = 1`; all-nodes on a 3-member replica set → `N = 3`). Examples: one secondary → about **1.5 GB**; three nodes → about **2.2 GB**.
- This is a **rule of thumb**, not a limit. FTDC is typically ~100–500 MB per `mongod`. **Mongod logs are uncapped** and often dominate; busy hosts with large log files can need several extra GB. Command outputs (`df`, `ulimit`, `rs.*`, `sh.status`) are tiny.
- **During the run**, mongo-diagnostic-collector **aborts** if free space on the current working directory’s filesystem drops below about **1.1 GB**. Check before you start:

```
df -h .
```

- After you have copied or compressed what you need to send, you can remove `./outputs/<cluster_name>/` to reclaim space.

## Usage

Follow these steps:

1. Download the latest release: [https://github.com/mongodb-labs/mongo-diagnostic-collector/releases](https://github.com/mongodb-labs/mongo-diagnostic-collector/releases) 
2. Transfer the binary to a machine that can access the MongoDB nodes.
3. Make it executable:

```
chmod +x mongo-diagnostic-collector
```

1. Run using a config file (recommended) or interactively:

**With a config file** — connection details come from the file (easy to re-run and fix). If `username` is set, mongo-diagnostic-collector still prompts for the MongoDB password (it is never stored in the file):

```
./mongo-diagnostic-collector -config mongo-diagnostic-collector.config.json
```

**Interactively** — follow on-screen prompts for cluster name, seed host/port, MongoDB credentials, which artifacts to collect, SSH username (only if FTDC or logs are selected), and which nodes to collect (terminal UI — default):

```
./mongo-diagnostic-collector
```

**Web UI** (opt-in; not started unless you ask):

```
./mongo-diagnostic-collector web -addr 127.0.0.1:4041
```

Then open `http://127.0.0.1:4041` in a browser. See [Web UI (local and remote browser)](#web-ui-local-and-remote-browser).

Run `./<binary-name> -h` for a full summary of flags.

Flags:


| Flag                    | Purpose                                                                                                                                                                                              |
| ----------------------- | ---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `-config path`          | Load connection details from a JSON config file (recommended).                                                                                                                                       |
| `-generate-config path` | Write a sample config file to `path` and exit.                                                                                                                                                       |
| `-collect-nodes mode`   | Collection scope: `one-secondary`, `all-secondaries`, or `all-nodes`.                                                                                                                                |
| `-collect-data types`   | Which artifacts to collect: `all` (getMongoData, FTDC, mongod logs, and commands), or a comma-separated list of `getmongodata`, `ftdc`, `logs`, `commands`. `commands` alone collects only the command outputs. |
| `-redact-logs` | Mask values in exported MongoDB logs. An explicit `-redact-logs=true` or `-redact-logs=false` overrides the run configuration, subject to the administrator policy. |
| `-max-collections n`    | Collection-walk safelimit for getMongoData, unique-index `formatVersion`, the time-series check, and the `_id` type check. Default **2500**. Overrides `max_collections` in the config file.         |


### Config File (recommended)

A config file lets you set all connection details upfront so you never have to re-enter them. If a run fails, the error message tells you exactly which field to fix — just update the file and re-run.

**Step 1 — Generate a sample file:**

```
./<binary-name> -generate-config mongo-diagnostic-collector.config.json
```

This writes a `mongo-diagnostic-collector.config.json` file with placeholder values and prints a description of each field. The file is created with `0600` permissions to restrict read access to the config file.

**Step 2 — Edit the file with your values:**

```json
{
  "cluster_name":  "my-cluster",
  "seed_host":     "localhost",
  "seed_port":     "27017",
  "username":      "",
  "uri_options":   "",
  "ssh_username":  "",
  "collect_nodes":    "one-secondary",
  "collect_data":     "all",
  "redact_logs":      null,
  "max_collections":  2500
}
```


| Field             | Description                                                                                                                                                                                                                                                  |
| ----------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ |
| `cluster_name`    | Display name used for the output directory.                                                                                                                                                                                                                  |
| `seed_host`       | Reachable mongod/mongos used to discover other cluster members. Defaults to `localhost` if blank.                                                                                                                                                            |
| `seed_port`       | Port of the seed node. Defaults to `27017` if blank.                                                                                                                                                                                                         |
| `username`        | MongoDB admin username. Leave blank for clusters without authentication. If set, mongo-diagnostic-collector prompts for a password at startup (password is never stored in the config file).                                                                                     |
| `uri_options`     | Extra URI connection options in `name=value&name2=value2` format. **Do not include** `replicaSet` **here** — mongo-diagnostic-collector discovers topology itself.                                                                                                               |
| `ssh_username`    | OS username for SSH/rsync to remote nodes when collecting FTDC, logs, or `commands`. Leave blank if all nodes are on the same machine as mongo-diagnostic-collector. Ignored when `collect_data` is `getmongodata` only (FTDC/logs/`commands` off; remote `df` is then skipped). |
| `collect_nodes`   | Which nodes to collect from: `one-secondary` (default), `all-secondaries`, or `all-nodes`. Leave blank to be prompted interactively.                                                                                                                         |
| `collect_data`    | Which artifacts to collect: `all` (default), or a comma-separated list of `getmongodata`, `ftdc`, `logs`, `commands`. `commands` collects only the command outputs; `all` includes them, and the other choices do not. Leave blank to be prompted interactively.     |
| `redact_logs` | `true` masks log values, `false` requests raw logs, and `null` or omission leaves the choice to the terminal prompt or system policy. Applies when logs are selected. |
| `max_collections` | Collection-walk safelimit for getMongoData, unique-index `formatVersion`, the time-series check, and the `_id` type check. Default **2500**. Omit or `0` to use the default. `-max-collections` overrides this.                                              |


**Step 3 — Run:**

```
./<binary-name> -config mongo-diagnostic-collector.config.json
```

mongo-diagnostic-collector prints a summary of what was loaded from the file before proceeding, so you can confirm the values at a glance:

```
Loading config from: mongo-diagnostic-collector.config.json
  cluster_name:  my-cluster
  seed_host:     mongo-node1.internal
  seed_port:     27017
  username:      diag_user
  password:      [will prompt interactively]
  uri_options:   (none)
  ssh_username:  ubuntu
  collect_nodes: one-secondary
  collect_data:  all

Enter MongoDB Password:
```

The password prompt does not echo input to the screen. It is never stored in the config file or on disk — it only exists in memory for the duration of the run. For no-auth clusters (username left blank), the prompt is skipped entirely.

If a field fails validation, the error names the field and tells you which file to edit:

```
Config validation failed: config field "uri_options": FATAL: do not enter replicaSet in options
Fix the value in mongo-diagnostic-collector.config.json and re-run.
```

> **Note:** The `-collect-nodes` / `-collect-data` / `-max-collections` flags always take precedence over the matching config file values, which in turn take precedence over the interactive prompts.

### Web UI (local and remote browser)

`mongo-diagnostic-collector web` opens a page in your browser on the computer where collection runs. The terminal UI is still the default. The page does not start unless you run `mongo-diagnostic-collector web`.

The page is plain HTTP, at `http://127.0.0.1:4041`. It has no login. That is safe because the page never leaves this computer:

- Another computer on the network cannot open it. `mongo-diagnostic-collector web` refuses to listen on any address except this machine (`127.0.0.1` or `[::1]`). Do not look for a way to publish it.
- Anyone else logged in on **this** computer can open it. They can run a collection with the MongoDB password you already typed. Use your own workstation. On a shared jump host, prefer the terminal UI.
- If the browser is on a different computer, use the SSH tunnel below. The browser still opens `http://127.0.0.1` on the computer where you are sitting. SSH carries that to the computer where `mongo-diagnostic-collector web` is running.

Also worth knowing:

- The MongoDB password you type stays in memory for this run. It is not written to disk or to the log. It is kept only if you connect again as the same user, to the same host and port.
- While `mongosh` is running, that password is on its command line. Another person logged in on this computer can see it with `ps` until the command finishes. The terminal UI works the same way.
- SSH asks for its password and for host-key confirmation in the browser. mongo-diagnostic-collector never turns host-key checking off. If a key has changed, follow [TROUBLESHOOTING.md](TROUBLESHOOTING.md).
- Collected files are written under `./outputs/`. The directory is private to your account. Treat the files like the cluster data they came from.

The page also refuses a few browser tricks: a request addressed to some other name, a request that says it came from another website, a change that is not JSON, and embedding the page inside another site. Collection stays read-only, same as the terminal UI. See [Collection Details (read-only)](#collection-details-read-only).

#### Same machine (usual case)

Run `mongo-diagnostic-collector web` on the machine that can reach the MongoDB nodes, and open the browser **on that same machine**. No jump host and no SSH tunnel for the UI.

That includes common setups such as:

- Your laptop or bastion already on the customer network
- **VPN** (or similar) from your workstation so `mongod` / `mongos` ports are reachable directly — still just local `mongo-diagnostic-collector web` + local browser

```
./mongo-diagnostic-collector web -addr 127.0.0.1:4041
```

Open `http://127.0.0.1:4041` in a browser on that same machine.

VPN (or network access) is about **reaching MongoDB from the collector host**. It does **not** by itself require `-via` or SSH port forwarding for the web UI.

#### Remote browser via SSH (only when needed)

Use this **only when** the browser is on a **different** machine than where `mongo-diagnostic-collector web` runs — for example the workstation has no path to MongoDB (even via VPN), but a Linux jump host inside the customer network does. Collection stays on the jump host; the workstation browser only talks to a local forwarded port.

**On the jump host** (from a writable working directory):

```
./mongo-diagnostic-collector web -addr 127.0.0.1:4041
```

**On the workstation** — pick one:

**A. Tunnel helper** (opens `ssh -N -L …` only; does **not** start the remote web UI):

```
./mongo-diagnostic-collector web -via USER@JUMP_HOST
```

Then open `http://127.0.0.1:4041`. If local 4041 is busy:

```
./mongo-diagnostic-collector web -via USER@JUMP_HOST -local-port 18080
```

Open `http://127.0.0.1:18080`.

The tunnel helper asks SSH to exit if it cannot bind the local port, so a busy port fails immediately instead of showing a URL that leads to another program. The destination must be a `user@host` or an `ssh_config` `Host` alias. A value beginning with `-` is refused. SSH prompts for a password, passphrase, or host-key confirmation in your terminal, as usual.

**B. Plain SSH:**

```
ssh -L 4041:127.0.0.1:4041 USER@JUMP_HOST
```

Open `http://127.0.0.1:4041`.

**C. `~/.ssh/config` (repeatable):**

```
Host diag-jump
  HostName JUMP_HOST
  User USER
  LocalForward 4041 127.0.0.1:4041
```

Then `ssh diag-jump` (or `./mongo-diagnostic-collector web -via diag-jump`) and open `http://127.0.0.1:4041`.

The browser still opens `http://127.0.0.1` on your computer. That is the address the page expects.

On a shared jump host, every person logged in there can also open the page. It has no login. Prefer the terminal UI on a machine you share.

Prerequisites for this workflow:

- SSH access from the workstation to the jump host
- On the jump host, install `mongosh` or `mongo` and provide SSH access for remote file collection and host commands. Install `rsync` for remote FTDC or raw logs. Redacted logs use `jq` on the source host.
- The jump host must reach every discovered MongoDB member for the chosen collection scope
- For `-via` / SSH `-L`: `mongo-diagnostic-collector web` must already be running on the jump host

The workstation does **not** need direct connectivity to database hosts when collection runs on the jump host.

#### Direct access by hostname (not the supported remote mode)

Opening the page by the computer's hostname does not work. The page listens only on this machine, and `mongo-diagnostic-collector web` refuses any other address. Use the SSH tunnel above when the browser is somewhere else.

### Collection scope (which nodes)

After topology is discovered, mongo-diagnostic-collector asks **which nodes to collect from** (unless you pass a flag). You can also pass:

```
./<binary-name> -collect-nodes=one-secondary
./<binary-name> -collect-nodes=all-secondaries
./<binary-name> -collect-nodes=all-nodes
```

Run `./<binary-name> -h` for a short summary of flags.

- If `-collect-nodes` is set, it **overrides** the interactive menu (useful for scripts and CI).
- If stdin is **not** a terminal (non-interactive), the default is `one-secondary` without prompting.


| Value               | Behavior                                                                                                                                                                                                                                                                                                   |
| ------------------- | ---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| **one-secondary**   | A **single** secondary member only (smallest footprint; no extra mongos/config added).                                                                                                                                                                                                                     |
| **all-secondaries** | **Every shard secondary**. Config-server secondaries are not all included. On a **sharded** topology, mongo-diagnostic-collector also adds **one** mongos (first by hostname/port) and **one** config server: the **config primary** when its role is known, otherwise the first config member by hostname/port. |
| **all-nodes**       | **Every** host mongo-diagnostic-collector discovered: all shard `mongod`s (primaries and secondaries), **all** mongos, **all** config-server members. A full cluster capture: more nodes than secondary-only, so the run takes longer and the output directory is larger. Collection is still sequential (one node at a time). |


**Sharded clusters:** Use a **mongos** as the seed host when possible (same as before). For **all-secondaries**, one router and the config primary are included when the topology is detected as sharded. `getShardMap` lists shards and config servers, not mongos routers. mongo-diagnostic-collector reads `config.mongos` (routers that pinged in the last 10 minutes) and adds every one of them, so **all-nodes** collects every router, not only the seed. The time-series collection check (`$listCatalog` for `system.buckets.*`) and unique-index `formatVersion` run on shard `mongod`s (not mongos). `serverStatus().shardedIndexConsistency` runs on the **config-server primary** only. Other config members do not get that file. **all-secondaries** includes the config primary, so that file is collected there too. If auth is enabled, also create the collection user on **each shard replica set** (see [Prerequisites](#prerequisites)); a mongos-only cluster user is not enough for direct connections to shard `mongod`s. On **MongoDB 8.0+**, getMongoData on shard `mongod`s **and config servers** needs **`directShardOperations`** (on each shard-local user, and on the config-server user). Without it, getMongoData on those nodes fails while FTDC, logs, and `rs.*` still collect. See [Prerequisites](#prerequisites) for the replica-set → 1-shard conversion exception.

**Replica sets (non-sharded):** **all-secondaries** and **one-secondary** only collect secondary `mongod` members; there is no separate mongos/config layer.

**Standalone (single `mongod`):** If only **one** data node is discovered and it is **not** a secondary (normal for standalone), and you use options **1** or **2** without `-collect-nodes`, mongo-diagnostic-collector prints a **WARNING** and asks whether to collect from that **primary** anyway (**y** / **yes** to continue). There is no extra prompt when you pass `-collect-nodes` or when stdin is not a terminal—use `-collect-nodes=all-nodes` for unattended standalone runs.

### Collection data (which artifacts)

mongo-diagnostic-collector can limit **getMongoData**, **FTDC**, **mongod logs**, and the **command outputs**. The command outputs are `df -h`, `df -h <dbpath>`, `ulimit -a`, `rs.conf()`, `rs.status()`, `rs.printReplicationInfo()`, `rs.printSecondaryReplicationInfo()`, the time-series collection check and unique-index `formatVersion` on data-bearing mongods, `sh.status()` on mongos, and `serverStatus().shardedIndexConsistency` on the config-server primary. They are included in the default `all` choice (interactive option 1). `-collect-data=commands` collects **only** those outputs. Add `commands` to a comma-separated list when you want them with a smaller set.

By default it collects **all** types. To collect one type (for example getMongoData, or commands only), use:

```
./<binary-name> -collect-data=getmongodata
./<binary-name> -collect-data=ftdc
./<binary-name> -collect-data=logs
./<binary-name> -collect-data=commands
./<binary-name> -collect-data=getmongodata,ftdc
./<binary-name> -collect-data=all
```

Or set `"collect_data": "getmongodata"` in the config file.

- If `-collect-data` is set, it **overrides** the interactive menu.
- If stdin is **not** a terminal (non-interactive), the default is `all` without prompting.
- When only **getMongoData** is selected (no FTDC, logs, or `commands`), mongo-diagnostic-collector skips the SSH username prompt and ignores `ssh_username` in the config file. Remote `df -h` is then skipped for nodes that are not local; replica-set / mongos helpers still run over the MongoDB port.
- **`commands`** asks for the SSH username so remote `df` / `ulimit` can run. Replica-set and mongos helpers still use the MongoDB port.


| Value            | Behavior                                                                                                        |
| ---------------- | --------------------------------------------------------------------------------------------------------------- |
| **all**          | Collect getMongoData, FTDC, mongod logs, and command outputs (default).                                         |
| **getmongodata** | Run getMongoData / mongoWellnessChecker only (no FTDC, mongod log copy, or command outputs).                    |
| **ftdc**         | Copy FTDC metrics only (no command outputs).                                                                    |
| **logs**         | Copy mongod logs only (no command outputs).                                                                     |
| **commands**     | Command outputs only. No getMongoData, FTDC, or mongod logs.                                                    |


Combine types with commas. Aliases: `gmd` / `get-mongo-data` for getMongoData; `mongod-logs` / `log` for logs; `command` for commands.

**Interactive menu:** When prompted, choose one of five options:


| Choice          | Collects                                                   |
| --------------- | ---------------------------------------------------------- |
| **1** (default) | getMongoData, FTDC, mongod logs, and command outputs      |
| **2**           | getMongoData only                                          |
| **3**           | FTDC only                                                  |
| **4**           | mongod logs only                                           |
| **5**           | command outputs only                                       |


To combine types (for example getMongoData and logs without FTDC), use `-collect-data` or `collect_data` in the config file — there is no custom free-text option in the interactive menu.

**Collection progress:** During data collection, mongo-diagnostic-collector prints a progress bar and a per-node summary when collection finishes. The summary lists **only artifact types that were collected, failed, or selected but could not run** — types omitted from the selection are hidden. Successful tasks show `✓`; failed tasks show `!` (and the node line is marked `!` as well); selected artifacts that could not run (for example FTDC on a remote node with no SSH user) show `−`. Example when only getMongoData was selected:

```
  ✓ mongo1:27017  ✓ getMongoData  ✓ commands
```

Example when all types were selected but FTDC failed on one node:

```
  ! mongo1:27017  ✓ getMongoData  ! FTDC  ✓ logs  ✓ commands
```

### Cluster health pre-check

mongo-diagnostic-collector collects diagnostic data (getMongoData, FTDC, and/or mongod logs) against live (typically production) clusters, so it refuses to collect from any node while another cluster member is unreachable. Proceeding in that state can mask a partial outage and adds avoidable load to a cluster that is already degraded. This gate applies for every `-collect-data` selection, not only getMongoData.

The health check is a lightweight TCP probe (5-second timeout per node, sequential) against **every** node discovered by the topology finder — not just the nodes selected by `-collect-nodes`. On a sharded topology this includes all `mongod`s plus the `mongos` and config-server members that were discovered.

It runs in two phases:


| Phase              | When                                                                      | What happens on failure                                                                                                   |
| ------------------ | ------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------- |
| **pre-collection** | Once, right after topology discovery and before the first node is touched | mongo-diagnostic-collector aborts before any `getMongoData`, FTDC, or log copy work runs                                                      |
| **pre-iteration**  | At the start of every per-target iteration of the collection loop         | mongo-diagnostic-collector aborts before moving on to the next target, so a mid-run degradation does not stack additional load on the cluster |


When a node is unreachable, mongo-diagnostic-collector prints an `ERROR` banner listing every offending `host:port`, records a terminating message in the collector log (`collectorlog_*.log`), and exits with **code 1**. Example console output:

```
######################################################################
#                                 ERROR                              #
######################################################################

Cluster health check failed (pre-iteration).
The following MongoDB node(s) are unreachable:
  - shard0-rs1.example.net:27017

mongo-diagnostic-collector collects diagnostic data against live clusters; refusing to proceed while any cluster node is down to avoid added production risk.
Verify all members are healthy (e.g. rs.status()) and retry.
```

If you see this, verify the named member with `rs.status()` (or `sh.status()` on a sharded cluster), bring it back, and retry. There is no flag to bypass the check — it is intentional.

## Output Location

- Collected artifacts are written under `./outputs/<cluster_name>/`, with one subdirectory per node (`<hostname>_<port>`). Review this directory locally before sharing it.
- Per node you will typically see:
  - `getMongoData.json` — when getMongoData was selected
  - `ftdcarchive.tar.gz` — when FTDC was selected
  - `logarchive.tar.gz` — for raw logs, or `logarchive.redacted.tar.gz` for redacted logs
  - Diagnostic command outputs (when `commands` is selected; the default `all` includes it):
    - `df-h.txt` and `df-h-dbpath.txt` — host disk usage. Remote `df` needs an SSH username (asked when FTDC, logs, or `commands` is selected); without one the files record that df was skipped. `df -h <dbpath>` is omitted on mongos.
    - `ulimit-a.txt` — process limits on the node. Same SSH skip behavior as `df` when the node is remote and no SSH username was set.
    - `rs.conf.txt`, `rs.status.txt`, `rs.printReplicationInfo.txt`, `rs.printSecondaryReplicationInfo.txt` — replica-set helpers on replica-set `mongod`. Skipped on **standalone** (the files record the skip). On mongos these are replaced by `sh.status.txt`.
    - `timeseriesCollectionCheck.txt` and `uniqueIndexes.txt` — migration checks on a data-bearing `mongod`. Field-by-field meaning is in [Reading the migration checks](#reading-the-migration-checks).
    - `serverStatus.shardedIndexConsistency.txt` — on a **config-server primary** only (not mongos). If the collected config member is a secondary, the file records that skip. Use `-collect-nodes=all-nodes` on a sharded cluster to include the config primary.
- Typical runtime: ~2–15 minutes depending on cluster size and network conditions.
- mongo-diagnostic-collector does not create a cluster-level archive. After completion, compress the output directory (zip/tar.gz) yourself for upload.

## Reading the migration checks

These two files are written on every **data-bearing** `mongod` (a replica-set member or a shard `mongod`). They are not written on mongos, config servers, or arbiters. Each one stops at the [collection safelimit](#collection-safelimit-max-collections). `truncated: true` means the file is incomplete.

### `timeseriesCollectionCheck.txt`

[Time series collections](https://www.mongodb.com/docs/manual/core/timeseries-collections/) store their data in internal `system.buckets.*` collections. This file is the list of those collections on this node, from collectionless [`$listCatalog`](https://www.mongodb.com/docs/manual/reference/operator/aggregation/listCatalog/) on `admin`.

`buckets: []` means this node has no time series collections. A hit includes the owning database (for example `mydb.system.buckets.ts`).

### `uniqueIndexes.txt`

A [unique index](https://www.mongodb.com/docs/manual/core/index-unique/) other than `_id`. Starting in MongoDB 4.2, with feature compatibility 4.2 or greater, unique indexes use a [new internal format](https://www.mongodb.com/docs/v4.4/release-notes/4.2-compatibility/#4.2-feature-compatibility) that older binaries cannot read. mongo-diagnostic-collector reads WiredTiger `metadata.formatVersion` from [`$collStats`](https://www.mongodb.com/docs/manual/reference/operator/aggregation/collStats/) storage stats. It does not run `validate()`.

- `13` or `14` means the 4.2+ format (`newFormat: true`). Any other value is also copied into `oldFormat`.
- `allNewFormat: true` means every unique index that was checked uses that format.
- `truncated: true` means some collections were not checked, and `allNewFormat` is then `false`.

## mongo-diagnostic-collector logging

- After each execution, a log file is created in the current working directory. E.g: **collectorlog_1755165313.log**

## Internal Notes

- [getMongoData](https://github.com/mongodb/support-tools/blob/master/getMongoData/README.md)
  - mongo-diagnostic-collector invokes the mongo or mongosh shell with a compatible getMongoData.js script. Ensure the shell is in PATH. **mongosh** is preferred for consistent JSON from topology commands (`hello`, `getShardMap`, role detection). Collection-walk scripts share one cap: `-max-collections` / config `max_collections` (see [Collection safelimit](#collection-safelimit-max-collections)).
- Node selection uses shell output to classify **PRIMARY**, **SECONDARY**, **MONGOS**, etc. Keep **mongosh** up to date for best results on sharded clusters.
- Diagnostic command outputs are collected with the same mongosh/mongo `--eval` argv pattern as topology probes (hardcoded embedded scripts; no shell interpolation). Local `df` is `df` argv. Local `ulimit -a` is `sh -c` with a compile-time constant. Remotely, `df -h`, `df -h <dbpath>`, and `ulimit -a` run in **one** SSH session (dbpath only after the Unix path allowlist). For a remote node, OpenSSH connection sharing (`ControlMaster=auto`) reuses that session for FTDC rsync, log rsync, and the host commands so password SSH prompts once per node.
- [rsync](https://man7.org/linux/man-pages/man1/rsync.1.html)
  - Remote FTDC copy uses rsync include rules for dated metric files, so unrelated files in the diagnostic directory stay on the source host.
  - Remote mongod log copy adds `--include=<logfile>* --exclude=*`.
  - Note: The utility sequentially connects to each node, which may take time for deployments with a large number of nodes.

## Build from Source:

To build **mongo-diagnostic-collector** from source:

**Linux amd64 build steps example:**

1. Assume you are on a Linux amd64 machine
2. Clone the repo

```bash
git clone https://github.com/mongodb-labs/mongo-diagnostic-collector.git
```

1. Run the build:

```bash
GOOS=linux GOARCH=amd64 go build -o mongo-diagnostic-collector .
```

## License

[Apache 2.0](http://www.apache.org/licenses/LICENSE-2.0)

## Contributing

Pull requests are welcome. For significant changes, open an issue first to discuss scope and approach. Add or update tests where applicable.

## Security

mongo-diagnostic-collector is a read-only collector — see [Collection Details (read-only)](#collection-details-read-only). The web page is plain HTTP with no login, and it listens only on the computer where `mongo-diagnostic-collector web` is running. See [Web UI (local and remote browser)](#web-ui-local-and-remote-browser). SSH host-key verification is never disabled; if a key changes, follow [TROUBLESHOOTING.md](TROUBLESHOOTING.md). Do not include sensitive data (credentials, PII) in issues or PRs. For security disclosures, contact maintainers privately.

## Feedback / Issues

- [https://github.com/mongodb-labs/mongo-diagnostic-collector/issues](https://github.com/mongodb-labs/mongo-diagnostic-collector/issues)

## DISCLAIMER

**Please note:** all tools/ scripts in this repo are released for use "AS IS" **without any warranties of any kind**,
including, but not limited to their installation, use, or performance.  We disclaim any and all warranties, either
express or implied, including but not limited to any warranty of noninfringement, merchantability, and/ or fitness
for a particular purpose.  We do not warrant that the technology will meet your requirements, that the operation
thereof will be uninterrupted or error-free, or that any errors will be corrected.

Any use of these scripts and tools is **at your own risk**.  There is no guarantee that they have been through
thorough testing in a comparable environment and we are not responsible for any damage or data loss incurred with
their use.

You are responsible for reviewing and testing any scripts you run thoroughly before use in any non-testing environment.

Thanks,
The MongoDB Support Team
