// Command gen-contracts generates caic's versioned SDKs and the storage schema of each persisted data/vN package.
//
// It runs from backend/internal/server/api/v1, through go generate there.
package main

import (
	"errors"
	"flag"
	"fmt"
	"os"

	acpv1 "github.com/caic-xyz/caic/backend/internal/agent/acp/data/v1"
	antigravityv1 "github.com/caic-xyz/caic/backend/internal/agent/antigravity/data/v1"
	harnesscachev1 "github.com/caic-xyz/caic/backend/internal/agent/data/harnesscache/v1"
	appv1 "github.com/caic-xyz/caic/backend/internal/app/data/v1"
	authv1 "github.com/caic-xyz/caic/backend/internal/auth/data/v1"
	configv1 "github.com/caic-xyz/caic/backend/internal/config/data/v1"
	forgecachev1 "github.com/caic-xyz/caic/backend/internal/forge/forgecache/data/v1"
	preferencesv1 "github.com/caic-xyz/caic/backend/internal/preferences/data/v1"
	v1 "github.com/caic-xyz/caic/backend/internal/server/api/v1"
	auditv1 "github.com/caic-xyz/caic/backend/internal/server/data/audit/v1"
	headercachev15 "github.com/caic-xyz/caic/backend/internal/task/history/data/headercache/v15"
	inputqueuev1 "github.com/caic-xyz/caic/backend/internal/taskslog/data/inputqueue/v1"
	taskslogv3 "github.com/caic-xyz/caic/backend/internal/taskslog/data/v3"
	usagedbv1 "github.com/caic-xyz/caic/backend/internal/usagedb/data/v1"
	metricsdbv2 "github.com/caic-xyz/caic/metricsdb/data/v2"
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
	api := apisdkgen.NewAPI(
		"../../../../../sdk/caic", "CaicSDK",
		apisdkgen.NewVersion("v1", ".", v1.SDKAPI),
	)
	schemas := []apisdkgen.StorageSchema{
		apisdkgen.NewStorageSchema("../../../agent/acp/data/v1/schema.json", acpv1.Storage),
		apisdkgen.NewStorageSchema("../../../agent/antigravity/data/v1/schema.json", antigravityv1.Storage),
		apisdkgen.NewStorageSchema("../../../agent/data/harnesscache/v1/schema.json", harnesscachev1.Storage),
		apisdkgen.NewStorageSchema("../../../app/data/v1/schema.json", appv1.Storage),
		apisdkgen.NewStorageSchema("../../../auth/data/v1/schema.json", authv1.Storage),
		apisdkgen.NewStorageSchema("../../../config/data/v1/schema.json", configv1.Storage),
		apisdkgen.NewStorageSchema("../../../forge/forgecache/data/v1/schema.json", forgecachev1.Storage),
		apisdkgen.NewStorageSchema("../../../preferences/data/v1/schema.json", preferencesv1.Storage),
		apisdkgen.NewStorageSchema("../../data/audit/v1/schema.json", auditv1.Storage),
		apisdkgen.NewStorageSchema("../../../task/history/data/headercache/v15/schema.json", headercachev15.Storage),
		apisdkgen.NewStorageSchema("../../../taskslog/data/inputqueue/v1/schema.json", inputqueuev1.Storage),
		apisdkgen.NewStorageSchema("../../../taskslog/data/v3/schema.json", taskslogv3.Storage),
		apisdkgen.NewStorageSchema("../../../usagedb/data/v1/schema.json", usagedbv1.Storage),
		apisdkgen.NewStorageSchema("../../../../../metricsdb/data/v2/schema.json", metricsdbv2.Storage),
	}
	if *check {
		errs := make([]error, len(schemas)+1)
		errs[0] = api.Verify()
		for i := range schemas {
			errs[i+1] = schemas[i].Verify()
		}
		return errors.Join(errs...)
	}
	if err := api.Generate(); err != nil {
		return err
	}
	for i := range schemas {
		if err := schemas[i].Generate(); err != nil {
			return err
		}
	}
	return nil
}
