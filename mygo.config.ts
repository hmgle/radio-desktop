import { existsSync } from "node:fs";
import base from "./internal/buildinfo/mygo.base.json" with { type: "json" };

// Let MyGo staple the app before it goes into the DMG and the update archive.
const identity = process.env.MACOS_SIGNING_IDENTITY;
const keychain = process.env.MACOS_NOTARY_KEYCHAIN;
if (Boolean(identity) !== Boolean(keychain)) {
  throw new Error("Set MACOS_SIGNING_IDENTITY and MACOS_NOTARY_KEYCHAIN together");
}

// Packaged macOS builds include a dedicated speech worker helper signed with
// com.apple.security.cs.disable-library-validation so the main GUI keeps strict
// Hardened Runtime library validation.
const hasMacSpeechHelper =
  existsSync("resources/darwin-arm64/bin/radio-speech-worker") ||
  existsSync("resources/darwin-amd64/bin/radio-speech-worker");

export default {
  ...base,
  macos: {
    ...base.macos,
    signingIdentity: identity,
    notarize: keychain ? { keychainProfile: "radio-desktop", keychain } : undefined,
    helperEntitlements: hasMacSpeechHelper
      ? { "bin/radio-speech-worker": "packaging/macos-speech-worker.entitlements.plist" }
      : undefined,
  },
};
