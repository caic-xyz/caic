// Maps quota providers and coding-agent harnesses to Vite-bundled, content-hashed logo URLs.
import type { Harness, QuotaProvider } from "@sdk/types.gen";
import alibabaLogo from "./assets/logos/alibaba.png?url";
import anthropicLogo from "./assets/logos/anthropic.svg?url";
import antigravityLogo from "./assets/logos/antigravity.svg?url";
import cerebrasLogo from "./assets/logos/cerebras.png?url";
import claudecodeLogo from "./assets/logos/claudecode.svg?url";
import codexLogo from "./assets/logos/codex.svg?url";
import deepseekLogo from "./assets/logos/deepseek.svg?url";
import geminiLogo from "./assets/logos/gemini.svg?url";
import grokLogo from "./assets/logos/grok.png?url";
import groqLogo from "./assets/logos/groq.svg?url";
import opencodeLogo from "./assets/logos/opencode.svg?url";
import openrouterLogo from "./assets/logos/openrouter.svg?url";
import piLogo from "./assets/logos/pi.svg?url";
import runinfraLogo from "./assets/logos/runinfra.png?url";
import typesafeLogo from "./assets/logos/typesafe.png?url";
import xiaomiLogo from "./assets/logos/xiaomi.svg?url";
import zaiLogo from "./assets/logos/zai.svg?url";

const PROVIDER_LOGOS: Record<QuotaProvider, string> = {
  alibaba: alibabaLogo,
  anthropic: anthropicLogo,
  antigravity: antigravityLogo,
  cerebras: cerebrasLogo,
  claudecode: claudecodeLogo,
  codex: codexLogo,
  deepseek: deepseekLogo,
  gemini: geminiLogo,
  grok: grokLogo,
  groq: groqLogo,
  openrouter: openrouterLogo,
  runinfra: runinfraLogo,
  typesafe: typesafeLogo,
  xiaomi: xiaomiLogo,
  zai: zaiLogo,
};

const HARNESS_LOGOS: Record<Harness, string> = {
  antigravity: antigravityLogo,
  claude: claudecodeLogo,
  codex: codexLogo,
  dsh: deepseekLogo,
  opencode: opencodeLogo,
  pi: piLogo,
};

export function providerLogoURL(provider: QuotaProvider): string {
  return PROVIDER_LOGOS[provider];
}

export function harnessLogoURL(harness: string): string | undefined {
  return HARNESS_LOGOS[harness as Harness];
}
