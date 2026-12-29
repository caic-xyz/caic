// SettingsPage is the /settings route, wiring application state into the settings form.

import SettingsForm from "../components/SettingsForm";
import { createEffect, onCleanup } from "solid-js";
import { useAppState } from "../AppState";
import { useAuth } from "../AuthContext";
import { Layout } from "../components/Layout";

export default function SettingsPage() {
  const s = useAppState();
  const auth = useAuth();
  createEffect(() => {
    const names = s.runtimes().map((runtime) => runtime.name);
    for (const name of names) void s.loadImageRefreshStatus(name);
    const poll = setInterval(() => {
      for (const name of names) void s.loadImageRefreshStatus(name);
    }, 10000);
    onCleanup(() => clearInterval(poll));
  });
  return (
    <Layout>
      <SettingsForm
        selectedImage={s.selectedImage}
        setSelectedImage={s.setSelectedImage}
        harnessSettings={s.harnessSettings}
        setHarnessSettings={s.setHarnessSettings}
        runtimeSettings={s.runtimeSettings}
        updateRuntimeSettings={s.updateRuntimeSettings}
        purgeDelay={s.purgeDelay}
        setPurgeDelay={s.setPurgeDelay}
        mirrorGitTags={s.mirrorGitTags}
        setMirrorGitTags={s.setMirrorGitTags}
        runtimes={s.runtimes}
        harnesses={s.harnesses}
        selectedRuntimeName={s.selectedRuntimeName}
        setSelectedRuntimeName={s.setSelectedRuntimeName}
        wellKnownCaches={s.wellKnownCaches}
        setWellKnownCaches={s.setWellKnownCaches}
        wellKnownCachesList={s.wellKnownCachesList}
        wellKnownCacheSizes={s.wellKnownCacheSizes}
        cacheMappings={s.cacheMappings}
        setCacheMappings={s.setCacheMappings}
        customMounts={s.customMounts}
        setCustomMounts={s.setCustomMounts}
        settingsError={s.settingsError}
        settingsSaveState={s.settingsSaveState}
        markSettingsDraft={s.markSettingsDraft}
        autoFixCI={s.autoFixCI}
        setAutoFixCI={s.setAutoFixCI}
        autoFixPR={s.autoFixPR}
        setAutoFixPR={s.setAutoFixPR}
        mcpOAuthAvailable={s.mcpOAuthAvailable}
        oauthGrants={s.oauthGrants}
        oauthGrantError={s.oauthGrantError}
        loadOAuthGrants={s.loadOAuthGrants}
        oauthRevokeError={s.oauthRevokeError}
        revokingOAuthGrantID={s.revokingOAuthGrantID}
        revokeOAuthClientGrant={s.revokeOAuthClientGrant}
        isAdmin={auth.isAdmin}
        versionInfo={s.versionInfo}
        versionCheckError={s.versionCheckError}
        checkingUpdate={s.checkingUpdate}
        updating={s.updating}
        updateStatus={s.updateStatus}
        updateError={s.updateError}
        refreshingHarness={s.refreshingHarness}
        modelRefreshStatus={s.modelRefreshStatus}
        imageRefresh={s.imageRefresh}
        startImageRefresh={s.startImageRefresh}
        saveSettings={s.saveSettings}
        checkForUpdate={s.checkForUpdate}
        triggerServerUpdate={s.triggerServerUpdate}
        refreshAvailableModels={s.refreshAvailableModels}
        applyTailscaleKey={s.applyTailscaleKey}
      />
    </Layout>
  );
}
