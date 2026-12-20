// Command gen-contracts generates caic's versioned SDKs and the storage schema of each persisted data/vN package.
//
// It runs from backend/internal/server/api/v1, through go generate there.
package main

import (
	"bytes"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	acpv1 "github.com/caic-xyz/caic/backend/internal/agent/acp/data/v1"
	antigravityv1 "github.com/caic-xyz/caic/backend/internal/agent/antigravity/data/v1"
	harnesscachev2 "github.com/caic-xyz/caic/backend/internal/agent/data/harnesscache/v2"
	appv1 "github.com/caic-xyz/caic/backend/internal/app/data/v1"
	authv2 "github.com/caic-xyz/caic/backend/internal/auth/data/v2"
	configv1 "github.com/caic-xyz/caic/backend/internal/config/data/v1"
	forgecachev2 "github.com/caic-xyz/caic/backend/internal/forge/forgecache/data/v2"
	preferencesv1 "github.com/caic-xyz/caic/backend/internal/preferences/data/v1"
	preferencesv2 "github.com/caic-xyz/caic/backend/internal/preferences/data/v2"
	v1 "github.com/caic-xyz/caic/backend/internal/server/api/v1"
	v2 "github.com/caic-xyz/caic/backend/internal/server/api/v2"
	auditv2 "github.com/caic-xyz/caic/backend/internal/server/data/audit/v2"
	smoketestv1 "github.com/caic-xyz/caic/backend/internal/smoketest/data/v1"
	headercachev17 "github.com/caic-xyz/caic/backend/internal/task/history/data/headercache/v17"
	inputqueuev1 "github.com/caic-xyz/caic/backend/internal/taskslog/data/inputqueue/v1"
	taskslogv3 "github.com/caic-xyz/caic/backend/internal/taskslog/data/v3"
	taskslogv4 "github.com/caic-xyz/caic/backend/internal/taskslog/data/v4"
	usagedbv1 "github.com/caic-xyz/caic/backend/internal/usagedb/data/v1"
	metricsdbv3 "github.com/caic-xyz/caic/metricsdb/data/v3"
	"github.com/maruel/apisdkgen"
	"github.com/maruel/apisdkgen/apispec"
)

func main() {
	if err := mainImpl(); err != nil {
		fmt.Fprintf(os.Stderr, "gen-contracts: %v\n", err)
		os.Exit(1)
	}
}

func mainImpl() error {
	check := flag.Bool("check", false, "verify generated SDKs and storage schemas without writing them")
	flag.Parse()
	apis := []apisdkgen.API{
		apisdkgen.NewAPI(
			"../../../../../sdk/caic", "CaicSDK",
			// TODO(2026-12-23): delete v1 once this date has passed and two release tags contain v2.
			apisdkgen.NewVersion("v1", ".", v1.SDKAPI),
			apisdkgen.NewVersion("v2", "../v2", v2.SDKAPI),
		),
	}
	schemas := []apisdkgen.StorageSchema{
		apisdkgen.NewStorageSchema("../../../agent/acp/data/v1/schema.json", acpv1.Storage),
		apisdkgen.NewStorageSchema("../../../agent/antigravity/data/v1/schema.json", antigravityv1.Storage),
		apisdkgen.NewStorageSchema("../../../agent/data/harnesscache/v2/schema.json", harnesscachev2.Storage),
		apisdkgen.NewStorageSchema("../../../app/data/v1/schema.json", appv1.Storage),
		apisdkgen.NewStorageSchema("../../../auth/data/v2/schema.json", authv2.Storage),
		apisdkgen.NewStorageSchema("../../../config/data/v1/schema.json", configv1.Storage),
		apisdkgen.NewStorageSchema("../../../forge/forgecache/data/v2/schema.json", forgecachev2.Storage),
		apisdkgen.NewStorageSchema("../../../preferences/data/v1/schema.json", preferencesv1.Storage),
		apisdkgen.NewStorageSchema("../../../preferences/data/v2/schema.json", preferencesv2.Storage),
		apisdkgen.NewStorageSchema("../../data/audit/v2/schema.json", auditv2.Storage),
		apisdkgen.NewStorageSchema("../../../smoketest/data/v1/schema.json", smoketestv1.Storage),
		apisdkgen.NewStorageSchema("../../../task/history/data/headercache/v17/schema.json", headercachev17.Storage),
		apisdkgen.NewStorageSchema("../../../taskslog/data/inputqueue/v1/schema.json", inputqueuev1.Storage),
		apisdkgen.NewStorageSchema("../../../usagedb/data/v1/schema.json", usagedbv1.Storage),
		apisdkgen.NewStorageSchema("../../../../../metricsdb/data/v3/schema.json", metricsdbv3.Storage),
	}
	if err := unreleasedSchema("../../../taskslog/data/v4/schema.json", taskslogv4.Storage, *check); err != nil {
		return err
	}
	if err := unreleasedSchema("../../../taskslog/data/v3/schema.json", taskslogv3.Storage, *check); err != nil {
		return err
	}
	if *check {
		return apisdkgen.Verify(apis, schemas)
	}
	return apisdkgen.Generate(apis, schemas)
}

// unreleasedSchema generates or verifies the schema at path without comparing
// it with the release in the most recent tag: it renders from a copy of the
// declaring package outside the Git work tree.
//
// TODO: Move taskslog/data/v3 and v4 back to apisdkgen.NewStorageSchema once
// the most recent tag reachable from HEAD contains both schema files:
//   - v4: the release check reports its typed "t" and "subtype" fields as
//     narrowed from string to an enum, but the enums list every value
//     released writers produced and the reader accepts any string; the owner
//     approved this one-off exception.
//   - v3: v0.16.0 and earlier wrote it, but no tag holds its schema file, so
//     the check counts it as unreleased and rejects its time.Time started_at.
func unreleasedSchema(path string, spec apispec.Storage, check bool) error {
	dir, err := os.MkdirTemp("", "gen-contracts-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	sources, err := filepath.Glob(filepath.Join(filepath.Dir(path), "*.go"))
	if err != nil {
		return err
	}
	for _, src := range sources {
		if strings.HasSuffix(src, "_test.go") {
			continue
		}
		data, err := os.ReadFile(src) //nolint:gosec // src lists the declaring package of a fixed schema path.
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, filepath.Base(src)), data, 0o600); err != nil { //nolint:gosec // The copy stays in the directory created above.
			return err
		}
	}
	tmp := filepath.Join(dir, filepath.Base(path))
	schema := apisdkgen.NewStorageSchema(tmp, spec)
	if err := schema.Generate(); err != nil {
		return err
	}
	want, err := os.ReadFile(tmp) //nolint:gosec // tmp is inside the directory created above.
	if err != nil {
		return err
	}
	if check {
		got, err := os.ReadFile(path) //nolint:gosec // path is a fixed schema path in this repository.
		if err != nil {
			return err
		}
		if !bytes.Equal(got, want) {
			return fmt.Errorf("%s is stale; run go generate", path)
		}
		return nil
	}
	if got, err := os.ReadFile(path); err == nil && bytes.Equal(got, want) { //nolint:gosec // path is a fixed schema path in this repository.
		return nil
	}
	return os.WriteFile(path, want, 0o600) //nolint:gosec // path is a fixed schema path in this repository.
}
