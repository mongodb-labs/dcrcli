// Copyright 2023 MongoDB Inc
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//	http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/briandowns/spinner"
	"golang.org/x/term"

	"mongo-diagnostic-collector/collectdata"
	"mongo-diagnostic-collector/collectnodes"
	"mongo-diagnostic-collector/collectorconfig"
	"mongo-diagnostic-collector/collectorlogger"
	"mongo-diagnostic-collector/collectoroutdir"
	"mongo-diagnostic-collector/diagcommands"
	"mongo-diagnostic-collector/diskspace"
	"mongo-diagnostic-collector/fscopy"
	"mongo-diagnostic-collector/ftdcarchiver"
	"mongo-diagnostic-collector/mongocredentials"
	"mongo-diagnostic-collector/mongologarchiver"
	"mongo-diagnostic-collector/mongosh"
	"mongo-diagnostic-collector/sshctl"
	"mongo-diagnostic-collector/termui"
	"mongo-diagnostic-collector/topologyfinder"
	"mongo-diagnostic-collector/webui"
)

func checkEmptyDirectory(OutputPrefix string) string {
	if isDirectoryExist(OutputPrefix) {
		return OutputPrefix[:len(OutputPrefix)-1] + "_" + strconv.FormatInt(
			time.Now().Unix(),
			10,
		) + "/"
	}
	return OutputPrefix
}

func isDirectoryExist(OutputPrefix string) bool {
	_, err := os.Stat(OutputPrefix)
	return !os.IsNotExist(err)
}

// isMongoNodeAlive checks if a MongoDB node is reachable at the specified hostname and port.
// It attempts to establish a TCP connection to the given address within a 5-second timeout.
// Parameters:
// - hostname: The hostname or IP address of the MongoDB node.
// - port: The port number on which the MongoDB node is listening.
// Returns:
// - bool: True if the node is reachable, false otherwise.
// - error: An error object if the connection attempt fails.
func isMongoNodeAlive(hostname string, port int) (bool, error) {
	// Attempt to connect to the MongoDB host on the specified port
	conn, err := net.DialTimeout("tcp", net.JoinHostPort(hostname, strconv.Itoa(port)), 5*time.Second)
	if err != nil {
		return false, err
	}
	conn.Close()
	return true, nil
}

// checkAllNodesAlive probes every supplied cluster node with isMongoNodeAlive and
// returns the subset of nodes that did not respond, along with the last connection
// error observed. Probes are sequential to match the conservative, low-footprint
// network behaviour of the rest of mongo-diagnostic-collector.
// Each probe result is logged: Debug for reachable nodes, Error for unreachable.
// Parameters:
// - nodes: All cluster nodes discovered by the topology finder.
// - collectorLog: Logger used to record per-node probe results.
// Returns:
// - []topologyfinder.ClusterNode: Nodes that failed the TCP probe.
// - error: The last connection error observed while probing; informational only and may be nil even when unreachable nodes are present.
func checkAllNodesAlive(
	nodes []topologyfinder.ClusterNode,
	collectorLog *collectorlogger.CollectorLogger,
) ([]topologyfinder.ClusterNode, error) {
	unhealthy := make([]topologyfinder.ClusterNode, 0)
	var lastErr error

	for _, n := range nodes {
		alive, err := isMongoNodeAlive(n.Hostname, n.Port)
		if !alive {
			if err != nil {
				lastErr = err
				collectorLog.Error(
					fmt.Sprintf(
						"Health check: MongoDB node %s:%d is unreachable: %v",
						n.Hostname, n.Port, err,
					),
				)
			} else {
				collectorLog.Error(
					fmt.Sprintf(
						"Health check: MongoDB node %s:%d is unreachable",
						n.Hostname, n.Port,
					),
				)
			}
			unhealthy = append(unhealthy, n)
			continue
		}
		collectorLog.Debug(
			fmt.Sprintf("Health check: MongoDB node %s:%d is reachable", n.Hostname, n.Port),
		)
	}

	return unhealthy, lastErr
}

// abortIfAnyNodeUnhealthy probes every cluster node and terminates the run when any
// node is unreachable. mongo-diagnostic-collector collects diagnostic data (getMongoData, FTDC, and/or
// mongod logs) against live (typically production) clusters; proceeding while a
// member is already down risks further degrading availability. The gate is invoked
// once before the per-target collection loop starts and again at the top of every
// iteration so that degradations occurring mid-run also stop the tool.
// Parameters:
// - nodes: All cluster nodes discovered by the topology finder.
// - phase: Short label included in log/console messages (e.g. "pre-collection", "pre-iteration") used to disambiguate where the gate fired.
// - collectorLog: Logger used to emit health-check progress and failure details.
func abortIfAnyNodeUnhealthy(
	nodes []topologyfinder.ClusterNode,
	phase string,
	collectorLog *collectorlogger.CollectorLogger,
	ui *termui.UI,
) {
	collectorLog.Info(
		fmt.Sprintf("Health check (%s): probing %d cluster node(s)", phase, len(nodes)),
	)

	unhealthy, lastErr := checkAllNodesAlive(nodes, collectorLog)
	if len(unhealthy) == 0 {
		collectorLog.Info(
			fmt.Sprintf("Health check (%s): all %d node(s) reachable", phase, len(nodes)),
		)
		return
	}

	unhealthyLines := make([]string, 0, len(unhealthy)+3)
	unhealthyLines = append(unhealthyLines, fmt.Sprintf("Cluster health check failed (%s).", phase))
	unhealthyLines = append(unhealthyLines, "The following MongoDB node(s) are unreachable:")
	for _, u := range unhealthy {
		unhealthyLines = append(unhealthyLines, fmt.Sprintf("  - %s:%d", u.Hostname, u.Port))
	}
	unhealthyLines = append(unhealthyLines,
		"mongo-diagnostic-collector collects diagnostic data against live clusters; refusing to proceed while any cluster node is down to avoid added production risk.",
		"Verify all members are healthy (e.g. rs.status()) and retry.",
	)
	if lastErr != nil {
		unhealthyLines = append(unhealthyLines, fmt.Sprintf("Last connection error: %v", lastErr))
	}
	ui.ErrorBanner("ERROR", unhealthyLines...)

	collectorLog.Error(
		fmt.Sprintf(
			"Terminating collector execution: %d cluster node(s) unhealthy during %s health check",
			len(unhealthy), phase,
		),
	)
	os.Exit(1)
}

func main() {
	if webui.IsAskpass() {
		os.Exit(webui.RunAskpass(os.Args[1:]))
	}
	if len(os.Args) > 1 && os.Args[1] == "web" {
		if err := webui.Run(os.Args[2:]); err != nil {
			log.Fatal(err)
		}
		return
	}

	var err error

	redactFlag := flag.Bool("redact-logs", false, "mask MongoDB log values and preserve field names")
	collectNodesFlag := flag.String("collect-nodes", "", "")
	collectDataFlag := flag.String("collect-data", "", "")
	maxCollectionsFlag := flag.Int("max-collections", 0, "")
	configFile := flag.String("config", "", "")
	generateConfig := flag.String("generate-config", "", "")
	flag.Usage = func() {
		w := os.Stderr
		bin := os.Args[0]
		fmt.Fprintf(w, "Usage: %s [options]\n\n", bin)
		fmt.Fprintf(w, "mongo-diagnostic-collector — collect diagnostic metadata from a MongoDB\n")
		fmt.Fprintf(w, "deployment (getMongoData, FTDC, logs, plus df/rs/sh, unique-index\n")
		fmt.Fprintf(w, "formatVersion, and the time-series collection check).\n")
		fmt.Fprintf(w, "Raw MongoDB logs may include application values. Use --redact-logs to mask values and preserve field names.\n")
		fmt.Fprintf(w, "Terminal UI is the default. Optional local web UI: %s web.\n", bin)
		fmt.Fprintf(w, "Default collection scope: one SECONDARY only.\n\n")
		fmt.Fprintf(w, "  %s web [-addr 127.0.0.1:4041] [-via USER@HOST] [-local-port N]\n", bin)
		fmt.Fprintf(w, "        Start the opt-in local web UI; run %s web -help for details.\n\n", bin)
		fmt.Fprintf(w, "Options:\n\n")
		fmt.Fprintf(w, "  -collect-nodes mode\n")
		fmt.Fprintf(w, "        Which members to collect from:\n")
		fmt.Fprintf(w, "          one-secondary     one SECONDARY only (default when non-interactive)\n")
		fmt.Fprintf(w, "          all-secondaries   every shard SECONDARY; if sharded, also one mongos + the config primary\n")
		fmt.Fprintf(w, "          all-nodes         every discovered host (mongod, mongos, config)\n")
		fmt.Fprintf(w, "        Omit to be prompted when stdin is a terminal.\n")
		fmt.Fprintf(w, "        Example: %s -collect-nodes all-secondaries\n\n", bin)
		fmt.Fprintf(w, "  -collect-data types\n")
		fmt.Fprintf(w, "        Which diagnostic artifacts to collect per target node:\n")
		fmt.Fprintf(w, "          all               getMongoData + FTDC + mongod logs + commands (default)\n")
		fmt.Fprintf(w, "          getmongodata      getMongoData JSON only\n")
		fmt.Fprintf(w, "          ftdc              FTDC metrics only\n")
		fmt.Fprintf(w, "          logs              mongod logs only\n")
		fmt.Fprintf(w, "          commands          command outputs only (df, ulimit, rs/sh,\n")
		fmt.Fprintf(w, "                            time-series check, unique indexes)\n")
		fmt.Fprintf(w, "        Combine with commas, e.g. getmongodata,ftdc.\n")
		fmt.Fprintf(w, "        Omit to be prompted when stdin is a terminal.\n")
		fmt.Fprintf(w, "        Example: %s -collect-data getmongodata\n\n", bin)
		fmt.Fprintln(w, "  -redact-logs\n        Mask values on the MongoDB host with jq and preserve field names.")
		fmt.Fprintf(w, "  -max-collections n\n")
		fmt.Fprintf(w, "        Max user collections (or time-series buckets) walked by getMongoData,\n")
		fmt.Fprintf(w, "        unique-index formatVersion, and the time-series check.\n")
		fmt.Fprintf(w, "        Default %d. Overrides max_collections in the config file.\n", mongosh.DefaultMaxCollections)
		fmt.Fprintf(w, "        Example: %s -max-collections 10000\n\n", bin)
		fmt.Fprintf(w, "  -config path\n")
		fmt.Fprintf(w, "        JSON config file with connection details.\n")
		fmt.Fprintf(w, "        Create a sample with -generate-config.\n")
		fmt.Fprintf(w, "        Example: %s -config mongo-diagnostic-collector.config.json\n\n", bin)
		fmt.Fprintf(w, "  -generate-config path\n")
		fmt.Fprintf(w, "        Write a sample config file to path and exit.\n")
		fmt.Fprintf(w, "        Example: %s -generate-config mongo-diagnostic-collector.config.json\n", bin)
	}
	flag.Parse()
	if flag.NArg() != 0 {
		log.Fatal("unexpected positional argument; use named options (for example --redact-logs or --redact-logs=false)")
	}

	if *generateConfig != "" {
		if err := collectorconfig.GenerateSample(*generateConfig); err != nil {
			log.Fatal("Failed to write sample config file:", err)
		}
		genUI := termui.NewDefault()
		genUI.Header("Sample config created")
		genUI.Ok("Sample config written to: " + *generateConfig)
		genUI.Section("Fields")
		genUI.KeyValue("cluster_name", "display name for the output directory")
		genUI.KeyValue("seed_host", "reachable mongod/mongos used to discover other members (blank = localhost)")
		genUI.KeyValue("seed_port", "TCP port of the seed listener (blank = 27017)")
		genUI.KeyValue("username", "MongoDB admin username (blank = no auth; password is prompted, never stored)")
		genUI.KeyValue("uri_options", "extra URI options e.g. tls=true (do not include replicaSet)")
		genUI.KeyValue("ssh_username", "OS user for SSH/rsync to remote nodes for FTDC and logs (blank = local only)")
		genUI.KeyValue("collect_nodes", "one-secondary | all-secondaries | all-nodes (blank = prompt)")
		genUI.KeyValue("redact_logs", "mask values in exported MongoDB logs and preserve field names")
		genUI.KeyValue("collect_data", "all | getmongodata | ftdc | logs | commands (comma-separated OK; blank = prompt)")
		genUI.KeyValue("max_collections", fmt.Sprintf("collection-walk safelimit (blank/0 = %d; override with -max-collections)", mongosh.DefaultMaxCollections))
		os.Exit(0)
	}

	requiredRedaction, err := collectorconfig.RequiredLogRedaction()
	if err != nil {
		log.Fatal(err)
	}
	var redactChoice *bool
	flag.Visit(func(f *flag.Flag) {
		if f.Name == "redact-logs" {
			redactChoice = redactFlag
		}
	})
	debugModeEnv, isEnvSet := os.LookupEnv("MONGO_DIAGNOSTIC_COLLECTOR_DEBUG_MODE")
	debugMode := false
	if isEnvSet {
		debugMode, _ = strconv.ParseBool(debugModeEnv)
	}

	collectorLog := collectorlogger.CollectorLogger{}
	collectorLog.OutputPrefix = "./"
	collectorLog.FileName = "collectorlog"

	err = collectorLog.Create()
	if err != nil {
		log.Fatal("Unable to create log file abormal Exit:", err)
	}

	if debugMode {
		collectorLog.SetLogLevel(slog.LevelDebug)
	}

	ui := termui.NewDefault()
	ui.Info("Collector log file: " + collectorLog.Path())

	cred := mongocredentials.Mongocredentials{}
	cred.CollectorLog = &collectorLog

	remoteCred := fscopy.RemoteCred{}
	remoteCred.CollectorLog = &collectorLog

	// collectModeStr / collectDataStr merge CLI flags with any values from the config file.
	// A CLI flag always wins; config value is used when no flag is given.
	collectModeStr := *collectNodesFlag
	collectDataStr := *collectDataFlag
	maxCollections := *maxCollectionsFlag

	if *configFile != "" {
		cfg, err := collectorconfig.Load(*configFile)
		if err != nil {
			collectorLog.Error(err.Error())
			log.Fatal("Failed to load config file:", err)
		}

		if redactChoice == nil {
			redactChoice = cfg.RedactLogs
		}
		ui.Header("Config file")
		ui.Info("Loading config from: " + *configFile)
		ui.KeyValue("cluster_name", cfg.ClusterName)
		ui.KeyValue("seed_host", cfg.SeedHost)
		ui.KeyValue("seed_port", cfg.SeedPort)
		if cfg.Username != "" {
			ui.KeyValue("username", cfg.Username)
		} else {
			ui.KeyValue("username", "(none — no-auth cluster)")
		}
		if cfg.Username != "" {
			ui.KeyValue("password", "[will prompt interactively]")
		} else {
			ui.KeyValue("password", "(none — no-auth cluster)")
		}
		if cfg.URIOptions != "" {
			ui.KeyValue("uri_options", cfg.URIOptions)
		} else {
			ui.KeyValue("uri_options", "(none)")
		}
		if cfg.SSHUsername != "" {
			ui.KeyValue("ssh_username", cfg.SSHUsername)
		} else {
			ui.KeyValue("ssh_username", "(none — all nodes treated as local)")
		}
		if cfg.CollectNodes != "" {
			ui.KeyValue("collect_nodes", cfg.CollectNodes)
		} else {
			ui.KeyValue("collect_nodes", "(will prompt interactively)")
		}
		if cfg.CollectData != "" {
			ui.KeyValue("collect_data", cfg.CollectData)
		} else {
			ui.KeyValue("collect_data", "(will prompt interactively)")
		}
		if cfg.MaxCollections > 0 {
			ui.KeyValue("max_collections", strconv.Itoa(cfg.MaxCollections))
		} else {
			ui.KeyValue("max_collections", fmt.Sprintf("(default %d)", mongosh.DefaultMaxCollections))
		}
		ui.Blank()

		if err := cred.GetFromConfig(ui, cfg); err != nil {
			collectorLog.Error(err.Error())
			ui.ErrorBanner("Config validation failed", err.Error(), "Fix the value in "+*configFile+" and re-run.")
			os.Exit(1)
		}

		remoteCred.GetFromConfig(cfg)

		if collectModeStr == "" {
			collectModeStr = cfg.CollectNodes
		}
		if collectDataStr == "" {
			collectDataStr = cfg.CollectData
		}
		if maxCollections == 0 {
			maxCollections = cfg.MaxCollections
		}
	} else {
		ui.SetStepTotal(6)
		err = cred.Get(ui)
		if err != nil {
			collectorLog.Error(err.Error())
			log.Fatal("Error while getting DB credentials aborting!")
		}
	}

	if *maxCollectionsFlag < 0 || maxCollections < 0 {
		log.Fatal("Invalid -max-collections / max_collections: must be at least 1")
	}
	if maxCollections == 0 {
		maxCollections = mongosh.DefaultMaxCollections
	}
	if err := mongosh.SetMaxCollections(maxCollections); err != nil {
		log.Fatal(err)
	}
	collectorLog.Info(fmt.Sprintf("Collection safelimit: max-collections=%d", mongosh.MaxCollections()))

	isTerm := term.IsTerminal(int(syscall.Stdin))

	// Resolve which artifact types to collect before the SSH prompt so getMongoData-only
	// runs can skip asking for an SSH username.
	if *configFile == "" && isTerm {
		ui.EndStepSession()
	}
	if isTerm && strings.TrimSpace(collectDataStr) == "" {
		ui.Blank()
		ui.Header("Collection data")
	}
	collectData, err := collectdata.Resolve(collectDataStr, isTerm, ui)
	if err != nil {
		collectorLog.Error(err.Error())
		log.Fatal("Invalid collection data selection:", err)
	}
	if collectData.Logs && isTerm && !requiredRedaction && redactChoice == nil {
		choice, err := ui.AskYesNo("Redact MongoDB logs (mask values with ###, keep field names)?", true)
		if err != nil {
			log.Fatal(err)
		}
		redactChoice = &choice
	}
	redact, err := collectorconfig.ResolveLogRedaction(collectData.Logs, requiredRedaction, redactChoice)
	if err != nil {
		log.Fatal(err)
	}
	if collectData.Logs {
		mode := "raw"
		if redact {
			mode = "redacted"
		}
		if requiredRedaction {
			mode += " (required)"
		}
		ui.KeyValue("MongoDB logs", mode)
	}
	collectorLog.Info(fmt.Sprintf("Collect data: %s (%s)", collectData.String(), collectData.Description()))

	if *configFile == "" {
		if collectData.NeedsSSH() {
			err = remoteCred.Get(ui)
			if err != nil {
				collectorLog.Error(err.Error())
				log.Fatal("Error while getting SSH credentials aborting!")
			}
		} else {
			remoteCred.Available = false
			ui.Info("Skipping SSH username — FTDC and mongod logs were not selected.")
			ui.Blank()
			collectorLog.Info("Skipping SSH username prompt; FTDC and mongod logs not selected")
		}
	} else if !collectData.NeedsSSH() {
		// Config may still list an SSH user; ignore it when those artifacts are disabled.
		remoteCred.Available = false
		collectorLog.Info("SSH not required for selected collect-data types; remote FTDC/log copy disabled")
	}

	needCollectPrompt := isTerm && strings.TrimSpace(collectModeStr) == ""

	collectorLog.Info("Probing cluster topology")
	if needCollectPrompt {
		ui.EndStepSession()
		ui.Blank()
		ui.Header("Collection scope")
		ui.Info("Discovering cluster topology from seed node…")
	} else {
		ui.Info("Discovering cluster topology from seed node…")
	}

	s := spinner.New(spinner.CharSets[11], 100*time.Millisecond)
	s.Prefix = "  "
	s.Suffix = " Probing cluster…"
	s.Start()

	clustertopology := topologyfinder.TopologyFinder{}
	clustertopology.CollectorLog = &collectorLog

	clustertopology.MongoshCapture.S = &cred

	// discover all nodes of cluster
	err = clustertopology.GetAllNodes()
	if err != nil {
		collectorLog.Error(fmt.Sprintf("Error in Topology finding: %s", err.Error()))
		log.Fatal("Error in Topology finding cannot proceed aborting:", err)
	}

	// dedup any mongo node entries because public/private hostnames point to same ip
	err = clustertopology.KeepUniqueNodes()
	if err != nil {
		collectorLog.Warn(fmt.Sprintf("Unable to filter for unique hostnames non-fatal: %s", err.Error()))
	}

	err = clustertopology.ResolveReplicaStates()
	if err != nil {
		collectorLog.Warn(fmt.Sprintf("Could not fully resolve replica roles (collection may be limited): %s", err.Error()))
	}

	// Stop spinner so terminal echo and the collect-nodes prompt are visible (spinner redraw would hide input).
	s.Stop()
	ui.Blank()

	outputdir := collectoroutdir.CollectorOutputDir{}
	outputdir.OutputPrefix = checkEmptyDirectory("./outputs/" + cred.Clustername + "/")

	collectorLog.Info(
		fmt.Sprintf(
			"Seed Host: %s, Seed Port: %s", cred.Seedmongodhost, cred.Seedmongodport,
		),
	)

	collectorLog.Info(
		fmt.Sprintf(
			"Collector outputs directory: %s", outputdir.OutputPrefix,
		),
	)

	collectorLog.Info(
		fmt.Sprintf(
			"remote creds: %v, %v", remoteCred.Username, remoteCred.Available,
		),
	)

	collectMode, err := collectnodes.ResolveMode(collectModeStr, isTerm, ui)
	if err != nil {
		collectorLog.Error(err.Error())
		log.Fatal("Invalid collection scope:", err)
	}

	collectTargets, err := collectnodes.Select(clustertopology.Allnodes.Nodes, collectMode)
	if err != nil {
		nodes := clustertopology.Allnodes.Nodes
		if errors.Is(err, collectnodes.ErrNoSecondaries) &&
			collectMode != collectnodes.ModeAllNodes &&
			isTerm &&
			strings.TrimSpace(collectModeStr) == "" &&
			collectnodes.LooksLikeStandaloneMongod(nodes) {
			ok, perr := collectnodes.PromptStandaloneCollectPrimary(os.Stdin, os.Stdout)
			if perr != nil {
				collectorLog.Error(perr.Error())
				log.Fatal(perr)
			}
			if ok {
				collectTargets = collectnodes.StandalonePrimaryTargets(nodes)
				collectorLog.Info("User confirmed collection from standalone primary")
				ui.Ok("Proceeding: data will be collected from this primary (standalone).")
				ui.Blank()
			} else {
				log.Fatal("Aborted. For standalone use option 3 (all nodes), or pass --collect-nodes=all-nodes, or add a replica set secondary.")
			}
		} else {
			collectorLog.Error(err.Error())
			if errors.Is(err, collectnodes.ErrNoSecondaries) &&
				strings.TrimSpace(collectModeStr) != "" &&
				collectnodes.LooksLikeStandaloneMongod(nodes) {
				log.Fatal("No secondaries (standalone?). Use --collect-nodes=all-nodes, or run interactively without -collect-nodes to confirm primary collection.")
			}
			if errors.Is(err, collectnodes.ErrNoSecondaries) &&
				!isTerm &&
				collectnodes.LooksLikeStandaloneMongod(nodes) {
				log.Fatal("No secondaries (standalone?). Non-interactive run: use --collect-nodes=all-nodes.")
			}
			log.Fatal(err)
		}
	}

	collectorLog.Info(
		fmt.Sprintf(
			"Collect scope: mode=%s, %d target node(s) (from -collect-nodes or interactive prompt)",
			collectMode.String(),
			len(collectTargets),
		),
	)
	for _, t := range collectTargets {
		collectorLog.Info(fmt.Sprintf("Collection target: %s:%d (%s)", t.Hostname, t.Port, t.ReplicaState))
	}

	// Pre-collection cluster-wide health gate: refuse to start data collection if any
	// member of the discovered topology is already unreachable. Diagnostic collection
	// (getMongoData, FTDC, and/or mongod logs) runs against live (typically production)
	// clusters, so taking on additional risk while a node is down is unacceptable.
	abortIfAnyNodeUnhealthy(clustertopology.Allnodes.Nodes, "pre-collection", &collectorLog, ui)

	const collectionTasksPerNode = 4
	collectionHosts := make([]termui.CollectionHost, len(collectTargets))
	for i, t := range collectTargets {
		collectionHosts[i] = termui.CollectionHost{Hostname: t.Hostname, Port: t.Port}
	}
	cp := ui.CollectionStart(collectionHosts, collectionTasksPerNode)

	var redactionIssues []string
	for i, host := range collectTargets {

		// Per-iteration cluster-wide health gate: re-probe every node before moving on
		// to the next collection target so we never stack additional load on a cluster
		// that has degraded mid-run.
		abortIfAnyNodeUnhealthy(clustertopology.Allnodes.Nodes, "pre-iteration", &collectorLog, ui)

		collectorLog.Info(fmt.Sprintf("Collecting logs for MongoDB node - host: %s, port: %d", host.Hostname, host.Port))
		cp.BeginNode(i)
		// determine if the data collection should abort due to not enough free space
		// we keep approx 1GB as limit
		fsHasFreeSpace, err := hasFreeSpace()
		if err != nil {
			collectorLog.Warn("Warning cannot check free space for data collection.")
			ui.Warn("Cannot check free space for data collection; monitor free space (e.g. df -h output)")
		} else {
			if !fsHasFreeSpace {
				log.Fatal("aborting because not enough free space for data collection to continue")
			}
		}

		cred.Currentmongodhost = host.Hostname
		cred.Currentmongodport = strconv.Itoa(host.Port)
		cred.SetMongoURI()

		outputdir.Hostname = cred.Currentmongodhost
		outputdir.Port = cred.Currentmongodport
		err = outputdir.CreateCollectorOutputDir()
		if err != nil {
			collectorLog.Error("Error creating output Directory for storing collector outputs")
			log.Fatal("Error creating output Directory for storing collector outputs")
		}

		isAliveBefore, aliveErr := isMongoNodeAlive(host.Hostname, host.Port)
		if aliveErr != nil {
			collectorLog.Error(fmt.Sprintf("Error checking if host: %s, port: %d is alive: \n %v", host.Hostname, host.Port, aliveErr))
		}

		if collectData.GetMongoData {
			c := mongosh.CaptureGetMongoData{}
			c.S = &cred
			c.Outputdir = &outputdir

			collectorLog.Info("Running getMongoData/mongoWellnessChecker")
			err = cp.RunTask(0, nil, func() error {
				return c.RunMongoShellWithEval()
			})
			if err != nil {
				collectorLog.Error(fmt.Sprintf("Error Running getMongoData %v", err))
			}

			isAliveAfter, err := isMongoNodeAlive(host.Hostname, host.Port)

			if !isAliveAfter && isAliveBefore {
				collectorLog.Error(fmt.Sprintf("MongoDB node %s:%d became unreachable after collecting getMongoData.\n %v", host.Hostname, host.Port, err))

				ui.ErrorBanner(
					"ERROR",
					fmt.Sprintf("MongoDB node %s:%d is unreachable post getMongoData collection.", host.Hostname, host.Port),
					"Terminating the execution!",
				)

				collectorLog.Error("Terminating collector execution")
				os.Exit(1)

			} else {
				collectorLog.Info(fmt.Sprintf("MongoDB node %s:%d is reachable after collecting getMongoData...", host.Hostname, host.Port))
			}
		} else {
			collectorLog.Info("Skipping getMongoData (not selected via -collect-data)")
			cp.SkipTaskNotSelected(0, "getMongoData", "not selected via -collect-data")
		}

		isLocalHost := false
		var errtest error

		hostname := host.Hostname
		isLocalHost, errtest = isHostnameALocalHost(hostname)
		if errtest != nil {
			collectorLog.Error(
				fmt.Sprintf(
					"Error determining if Hostname is a LocalHost or not. Assuming Remote node: %v",
					errtest,
				),
			)
			// log.Fatal("Error determining if Hostname is a LocalHost or not :", errtest)
		}

		runFTDC := collectData.FTDC
		runLogs := collectData.Logs

		var sshMuxPath string
		var sshMuxCleanup func()
		var sshOpts []string
		if !isLocalHost && remoteCred.Available {
			path, cleanup, muxErr := sshctl.PreparePath()
			if muxErr != nil {
				collectorLog.Warn("SSH connection sharing unavailable: " + muxErr.Error())
			} else {
				sshMuxPath = path
				sshMuxCleanup = cleanup
				sshOpts = sshctl.MuxArgs(sshMuxPath)
				collectorLog.Info("SSH connection sharing enabled for this node (one password prompt for FTDC, logs, and host commands)")
			}
		}

		if !runFTDC && !runLogs {
			collectorLog.Info("Skipping FTDC and mongod logs (not selected via -collect-data)")
			cp.SkipTaskNotSelected(1, "FTDC data", "not selected via -collect-data")
			cp.SkipTaskNotSelected(2, "mongod logs", "not selected via -collect-data")
		} else if isLocalHost {
			collectorLog.Info(
				fmt.Sprintf("%s is a local hostname. Performing Local Copying.", hostname),
			)

			if runFTDC {
				collectorLog.Info("Running FTDC Archiving")
				err = cp.RunTask(1, nil, func() error {
					ftdcarchive := ftdcarchiver.FTDCarchive{}
					ftdcarchive.Mongo.S = &cred
					ftdcarchive.Outputdir = &outputdir
					return ftdcarchive.Start()
				})
				if err != nil {
					collectorLog.Error(fmt.Sprintf("Error in FTDCArchive: %v", err))
				}
			} else {
				collectorLog.Info("Skipping FTDC (not selected via -collect-data)")
				cp.SkipTaskNotSelected(1, "FTDC data", "not selected via -collect-data")
			}

			if runLogs {
				collectorLog.Info("Running mongo log Archiving")
				err = cp.RunTask(2, nil, func() error {
					logarchive := mongologarchiver.MongoDLogarchive{Redact: redact}
					logarchive.Mongo.S = &cred
					logarchive.Outputdir = &outputdir
					logarchive.CollectorLog = &collectorLog
					return runLogTask(redact, &logarchive.Mongo, logarchive.Start)
				})
				if err != nil {
					if errors.Is(err, context.Canceled) {
						os.Exit(130)
					}
					if redact {
						redactionIssues = append(redactionIssues, fmt.Sprintf("%s:%d: %v", host.Hostname, host.Port, err))
					}
					collectorLog.Error(fmt.Sprintf("Error in LogArchive: %v", err))
				}
			} else {
				collectorLog.Info("Skipping mongod logs (not selected via -collect-data)")
				cp.SkipTaskNotSelected(2, "mongod logs", "not selected via -collect-data")
			}

		} else {
			if remoteCred.Available {
				collectorLog.Info(fmt.Sprintf("%s is not a local hostname. Proceeding with remote Copier.", hostname))

				remotecopyJob := fscopy.FSCopyJob{}
				remotecopyJob.CollectorLog = &collectorLog
				remotecopyJob.SSHClientOptions = sshOpts

				tempdir := collectoroutdir.CollectorOutputDir{}
				tempdir.OutputPrefix = collectoroutdir.NewStagingPrefix(cred.Clustername)
				tempdir.Hostname = cred.Currentmongodhost
				tempdir.Port = cred.Currentmongodport
				err = tempdir.CreateCollectorOutputDir()
				if err != nil {
					collectorLog.Error(
						"Error creating temp output Directory for storing remote collector outputs",
					)
					log.Fatal(
						"Error creating temp output Directory for storing remote collector outputs",
					)
				}

				sshBase := termui.SSHTarget{
					User:      remoteCred.Username,
					Host:      cred.Currentmongodhost,
					MongoHost: host.Hostname,
					MongoPort: host.Port,
				}

				var buffer bytes.Buffer
				// Set once so logs-only collection still has SSH target and a non-nil Output.
				remotecopyJob.Src.IsLocal = false
				remotecopyJob.Src.Username = []byte(remoteCred.Username)
				remotecopyJob.Src.Hostname = []byte(cred.Currentmongodhost)
				remotecopyJob.Output = &buffer
				remotecopyJob.Dst.Path = []byte(tempdir.Path())

				if runFTDC {
					collectorLog.Info("Running FTDC Archiving")
					ftdcSSH := sshBase
					ftdcSSH.Purpose = "FTDC data"
					err = cp.RunTask(1, &ftdcSSH, func() error {
						remoteFTDCArchiver := ftdcarchiver.RemoteFTDCarchive{}
						remoteFTDCArchiver.RemoteCopyJob = &remotecopyJob
						remoteFTDCArchiver.Mongo.S = &cred
						remoteFTDCArchiver.Outputdir = &outputdir
						remoteFTDCArchiver.TempOutputdir = &tempdir
						return remoteFTDCArchiver.Start()
					})
					if err != nil {
						collectorLog.Error(fmt.Sprintf("Error in Remote FTDC Archive for this node: %v", err))
					}

					collectorLog.Debug(fmt.Sprintf("remote copy job output %s:", buffer.String()))
					buffer.Reset()
				} else {
					collectorLog.Info("Skipping FTDC (not selected via -collect-data)")
					cp.SkipTaskNotSelected(1, "FTDC data", "not selected via -collect-data")
				}

				if runLogs {
					remotecopyJobWithPattern := fscopy.FSCopyJobWithPattern{}
					remotecopyJobWithPattern.CollectorLog = &collectorLog
					remotecopyJobWithPattern.CopyJobDetails = &remotecopyJob

					collectorLog.Info("Running mongo log Archiving")
					logsSSH := sshBase
					logsSSH.Purpose = "mongod logs"
					err = cp.RunTask(2, &logsSSH, func() error {
						remoteLogArchiver := mongologarchiver.RemoteMongoDLogarchive{Redact: redact}
						remoteLogArchiver.RemoteCopyJob = &remotecopyJobWithPattern
						remoteLogArchiver.Mongo.S = &cred
						remoteLogArchiver.Outputdir = &outputdir
						remoteLogArchiver.TempOutputdir = &tempdir
						remoteLogArchiver.CollectorLog = &collectorLog
						return runLogTask(redact, &remoteLogArchiver.Mongo, remoteLogArchiver.Start)
					})
					if err != nil {
						if errors.Is(err, context.Canceled) {
							if sshMuxPath != "" {
								sshctl.Exit(remoteCred.Username, cred.Currentmongodhost, sshMuxPath)
							}
							if sshMuxCleanup != nil {
								sshMuxCleanup()
							}
							os.Exit(130)
						}
						if redact {
							redactionIssues = append(redactionIssues, fmt.Sprintf("%s:%d: %v", host.Hostname, host.Port, err))
						}
						collectorLog.Error(fmt.Sprintf("Error in Remote Log Archive for this node: %v", err))
					}
					collectorLog.Debug(fmt.Sprintf("remote copy job output %s:", buffer.String()))
					buffer.Reset()
				} else {
					collectorLog.Info("Skipping mongod logs (not selected via -collect-data)")
					cp.SkipTaskNotSelected(2, "mongod logs", "not selected via -collect-data")
				}
			} else {
				skipped := remoteCopySkippedLabels(runFTDC, runLogs)
				collectorLog.Warn(
					fmt.Sprintf(
						"%s does not run on the collector host and no SSH username was set; skipping %s for this node",
						hostname,
						skipped,
					),
				)
				if runFTDC {
					cp.SkipTask(1, "FTDC data", "node not on collector host; no SSH user")
				} else {
					cp.SkipTaskNotSelected(1, "FTDC data", "not selected via -collect-data")
				}
				if runLogs {
					if redact {
						redactionIssues = append(redactionIssues, fmt.Sprintf("%s:%d: SSH user required for redacted logs", host.Hostname, host.Port))
					}
					cp.SkipTask(2, "mongod logs", "node not on collector host; no SSH user")
				} else {
					cp.SkipTaskNotSelected(2, "mongod logs", "not selected via -collect-data")
				}
			}
		}

		if !collectData.Commands {
			collectorLog.Info("Skipping diagnostic commands (not selected via -collect-data)")
			cp.SkipTaskNotSelected(3, "commands", "not selected via -collect-data")
		} else {
			collectorLog.Info("Running diagnostic command collection")
			var commandsSSH *termui.SSHTarget
			if !isLocalHost && remoteCred.Available {
				commandsSSH = &termui.SSHTarget{
					User:      remoteCred.Username,
					Host:      cred.Currentmongodhost,
					MongoHost: host.Hostname,
					MongoPort: host.Port,
					Purpose:   "diagnostic commands",
				}
			}
			err = cp.RunTask(3, commandsSSH, func() error {
				mongo := mongosh.CaptureGetMongoData{}
				mongo.S = &cred
				mongo.Outputdir = &outputdir
				col := diagcommands.Collector{
					Mongo:            &mongo,
					Outputdir:        &outputdir,
					ReplicaState:     host.ReplicaState,
					ShardMapHostRole: host.ShardMapHostRole,
					IsLocal:          isLocalHost,
					CollectorLog:     &collectorLog,
				}
				if !isLocalHost && remoteCred.Available {
					col.SSHUser = remoteCred.Username
					col.SSHHost = cred.Currentmongodhost
					col.SSHClientOptions = sshOpts
				}
				return col.Collect()
			})
			if err != nil {
				collectorLog.Error(fmt.Sprintf("Error collecting diagnostic commands: %v", err))
			}
		}

		if sshMuxPath != "" {
			sshctl.Exit(remoteCred.Username, cred.Currentmongodhost, sshMuxPath)
		}
		if sshMuxCleanup != nil {
			sshMuxCleanup()
		}

		cp.FinishNode()
	}

	cp.Finish()

	if len(redactionIssues) > 0 {
		ui.Header("Redacted log collection incomplete")
		for _, issue := range redactionIssues {
			ui.Warn(issue)
		}
		ui.Info("Outputs directory: " + outputdir.OutputPrefix)
		os.Exit(1)
	}
	ui.Header("Data collection complete")
	ui.Ok("Outputs directory: " + outputdir.OutputPrefix)
	collectorLog.Info("---End of Script Execution----")
}

// Allow an interrupted redacted archive to stop jq and SSH and remove staging
// before returning control to the terminal.
func runLogTask(redact bool, mongo *mongosh.CaptureGetMongoData, run func() error) error {
	if !redact {
		return run()
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	mongo.Context = ctx
	err := run()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}

func remoteCopySkippedLabels(runFTDC, runLogs bool) string {
	var parts []string
	if runFTDC {
		parts = append(parts, "FTDC")
	}
	if runLogs {
		parts = append(parts, "mongod logs")
	}
	return strings.Join(parts, " and ")
}

func hasFreeSpace() (bool, error) {
	processwd, err := os.Getwd()
	if err != nil {
		return false, err
	}
	const minimumFreeBytes = 1181116006 // 1.1 GiB
	return diskspace.HasAtLeast(processwd, minimumFreeBytes)
}

func getListOfHostIPsForHostname(hostname string) ([]net.IP, error) {
	listOfhostIPsForHostname, err := net.LookupIP(hostname)
	if err != nil {
		return nil, err
	}

	return listOfhostIPsForHostname, nil
}

func getLocalMachineInterfaces() ([]net.Interface, error) {
	localMachineInterfacesArray, err := net.Interfaces()
	if err != nil {
		return nil, err
	}
	return localMachineInterfacesArray, nil
}

func createAndInitializeArrayToHoldLocalIPAddresses() []net.IP {
	arrayOflocalIPsForMachine := make([]net.IP, 0)

	for i := 1; i <= 255; i++ {
		arrayOflocalIPsForMachine = append(arrayOflocalIPsForMachine, net.IPv4(127, 0, 0, byte(i)))
	}
	return arrayOflocalIPsForMachine
}

func determineLocalMachineAddresses(localMachineInterfaces []net.Interface) []net.IP {
	interfaceIPsArray := make([]net.IP, 0)

	for _, localMachineInterface := range localMachineInterfaces {
		interfaceAddresses, err := localMachineInterface.Addrs()
		if err != nil {
			continue
		}

		for _, interfaceAddress := range interfaceAddresses {
			var ip net.IP

			switch v := interfaceAddress.(type) {
			case *net.IPNet:
				ip = v.IP
			case *net.IPAddr:
				ip = v.IP
			}
			if ip != nil && !ip.IsLoopback() {
				interfaceIPsArray = append(interfaceIPsArray, ip)
			}
		}
	}

	return interfaceIPsArray
}

func isHostnameALocalHost(hostname string) (bool, error) {
	resolvedIPsForHostname, err := getListOfHostIPsForHostname(hostname)
	if err != nil {
		return false, err
	}

	localMachineInterfaces, err := getLocalMachineInterfaces()
	if err != nil {
		return false, err
	}

	localIPsForMachine := createAndInitializeArrayToHoldLocalIPAddresses()

	localIPsForMachine = append(
		localIPsForMachine,
		determineLocalMachineAddresses(localMachineInterfaces)...)

	for _, resolvedIP := range resolvedIPsForHostname {
		// Any loopback address (127.0.1.1, ::1, ...) is this machine.
		if resolvedIP.IsLoopback() {
			return true, nil
		}
		for _, localIP := range localIPsForMachine {
			if resolvedIP.Equal(localIP) {
				return true, nil
			}
		}
	}

	return false, nil
}
