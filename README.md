# SyncVault

SyncVault keeps your files in sync across your devices. Put files in a folder on your computer and they appear on your other computers and in your browser, where you can share them, restore old versions and lock private ones in an encrypted vault.

**[Try the live demo](https://vaultzen.duckdns.org)** and choose "Explore the demo" to look around without an account. If you sign up, please don't store anything important there.

<img src="docs/media/demo.webp" alt="Demo: a file put into the home page window arrives on the phone, a new account is created, files are uploaded and shown as a list and a grid, and one is shared with a password-protected link that a visitor unlocks" width="100%">

## Features

- **Fast sync.** Files are split into small chunks and only the changed ones are sent. Changing 1 MiB inside a 500 MiB file uploads about 2.5 MiB.
- **Desktop and web.** A desktop app for Windows and Linux keeps a folder in sync. The web app works on computers and phones, and changes show up live.
- **Undo for your files.** Every edit is kept as a version for 30 days, and the newest 50 after that. Deleted files stay in the trash for 30 days. When two devices edit the same file at once, both copies are kept.
- **Sharing.** Share folders with people as viewers or editors, or send a public link with a password, an expiry date and a download limit.
- **Encrypted vaults.** Vault files are encrypted on your device, so the server cannot read what is in them. File names are not hidden.
- **Passkeys.** Sign in with your fingerprint, face or device PIN, and sign out any device you no longer use.
- **Less storage used.** Identical chunks in your files are stored once, and compressed when that makes them smaller.

## Screenshots

<p align="center">
  <img src="docs/media/files.webp" alt="Files page on desktop in light mode" width="49%">
  <img src="docs/media/files-dark.webp" alt="Files page on desktop in dark mode" width="49%">
</p>
<p align="center">
  <img src="docs/media/signin.webp" alt="Sign-in page on desktop" width="74%">
  <img src="docs/media/phone.webp" alt="Files page on a phone" width="23%">
</p>

## How it works

```mermaid
flowchart LR
  subgraph Devices
    D[Desktop client<br/>Go, watches a folder]
    W[Web app<br/>React, WASM chunker]
  end
  D & W -- "Connect RPC<br/>metadata" --> C[Caddy<br/>HTTPS, reverse proxy]
  C --> A[API server<br/>Go, stateless]
  A --> P[(PostgreSQL<br/>metadata, change log)]
  A <--> V[(Valkey<br/>pub/sub, rate limits)]
  A -- "presigned URLs" --> D & W
  D & W -. "chunk bytes<br/>PUT / GET" .-> C
  C -.-> S[(SeaweedFS<br/>S3 API, chunks)]
  A --> S
```

The server keeps track of files, versions and changes. File contents travel separately, straight to and from the object store through short-lived signed links, so large transfers do not hold up the API.

## Built with

Go, React, TypeScript, WebAssembly, PostgreSQL, SeaweedFS and Valkey.

## Learn more

- [Architecture](docs/architecture.md)
- [Development guide](docs/development.md)
- [Operations guide](docs/operations.md)
