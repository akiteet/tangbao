import { existsSync } from "node:fs";
import { join } from "node:path";
import { defineConfig } from "mygo-cli";

import updatePublicKey from "./scripts/updater/mygo-update.pub?raw";

const localKey = process.env.APPDATA
  ? join(process.env.APPDATA, "tangbao-update-keys", "current", "mygo-update.key")
  : undefined;

const updateURL = process.env.TANGBAO_UPDATE_URL?.trim() || "https://updates.tangbao.app";
const updateGitHub = process.env.TANGBAO_UPDATE_GITHUB?.trim();

export default defineConfig({
  name: "糖包",
  slug: "tangbao",
  identifier: "app.tangbao.desktop",
  version: "0.1.0",
  publisher: "糖包",
  icon: "build/assets/icon.png",
  out: "build",
  windows: {
    displayName: "糖包",
    installDirName: "Tangbao",
  },
  updates: {
    publicKey: updatePublicKey.trim(),
    ...(updateGitHub ? { github: updateGitHub } : { url: updateURL }),
    privateKey: localKey && existsSync(localKey) ? localKey : undefined,
    deltas: 0,
  },
});
