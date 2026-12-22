// gen-contracts CLI: apisdkgen SDK generation, data/vN storage schema.json, -check

// Command gen-contracts generates caic's versioned SDKs and the storage schema of each persisted data/vN package.
//
// It runs from backend/internal/server/api, through go generate there.
package main

import (
	"flag"
	"fmt"
	"os"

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
	headercachev18 "github.com/caic-xyz/caic/backend/internal/task/history/data/headercache/v18"
	inputqueuev1 "github.com/caic-xyz/caic/backend/internal/taskslog/data/inputqueue/v1"
	taskslogv3 "github.com/caic-xyz/caic/backend/internal/taskslog/data/v3"
	taskslogv4 "github.com/caic-xyz/caic/backend/internal/taskslog/data/v4"
	usagedbv1 "github.com/caic-xyz/caic/backend/internal/usagedb/data/v1"
	metricsdbv3 "github.com/caic-xyz/caic/metricsdb/data/v3"
	"github.com/maruel/apisdkgen"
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
			"../../../../sdk/caic", "CaicSDK",
			// TODO(2026-12-23): delete v1 once this date has passed and two release tags contain v2.
			apisdkgen.NewVersion("v1", "v1", v1.SDKAPI),
			apisdkgen.NewVersion("v2", "v2", v2.SDKAPI),
		),
	}
	schemas := []apisdkgen.StorageSchema{
		apisdkgen.NewStorageSchema("../../agent/acp/data/v1/schema.json", acpv1.Storage),
		apisdkgen.NewStorageSchema("../../agent/antigravity/data/v1/schema.json", antigravityv1.Storage),
		apisdkgen.NewStorageSchema("../../agent/data/harnesscache/v2/schema.json", harnesscachev2.Storage),
		apisdkgen.NewStorageSchema("../../app/data/v1/schema.json", appv1.Storage),
		apisdkgen.NewStorageSchema("../../auth/data/v2/schema.json", authv2.Storage),
		apisdkgen.NewStorageSchema("../../config/data/v1/schema.json", configv1.Storage),
		apisdkgen.NewStorageSchema("../../forge/forgecache/data/v2/schema.json", forgecachev2.Storage),
		apisdkgen.NewStorageSchema("../../preferences/data/v1/schema.json", preferencesv1.Storage),
		apisdkgen.NewStorageSchema("../../preferences/data/v2/schema.json", preferencesv2.Storage),
		apisdkgen.NewStorageSchema("../data/audit/v2/schema.json", auditv2.Storage),
		apisdkgen.NewStorageSchema("../../smoketest/data/v1/schema.json", smoketestv1.Storage),
		apisdkgen.NewStorageSchema("../../task/history/data/headercache/v18/schema.json", headercachev18.Storage),
		apisdkgen.NewStorageSchema("../../taskslog/data/inputqueue/v1/schema.json", inputqueuev1.Storage),
		apisdkgen.NewStorageSchema("../../taskslog/data/v3/schema.json", taskslogv3.Storage),
		apisdkgen.NewStorageSchema("../../taskslog/data/v4/schema.json", taskslogv4.Storage),
		apisdkgen.NewStorageSchema("../../usagedb/data/v1/schema.json", usagedbv1.Storage),
		apisdkgen.NewStorageSchema("../../../../metricsdb/data/v3/schema.json", metricsdbv3.Storage),
	}
	if *check {
		return apisdkgen.Verify(apis, schemas)
	}
	return apisdkgen.Generate(apis, schemas)
}
