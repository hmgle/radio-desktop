import base from "./mygo.base.json" with { type: "json" };

// Let MyGo staple the app before it goes into the DMG and the update archive.
const identity = process.env.MACOS_SIGNING_IDENTITY;
const keychain = process.env.MACOS_NOTARY_KEYCHAIN;
if (Boolean(identity) !== Boolean(keychain)) {
  throw new Error("Set MACOS_SIGNING_IDENTITY and MACOS_NOTARY_KEYCHAIN together");
}

export default {
  ...base,
  macos: {
    ...base.macos,
    signingIdentity: identity,
    notarize: keychain ? { keychainProfile: "radio-desktop", keychain } : undefined,
  },
};
