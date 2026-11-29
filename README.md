# caic

Coding Agents in Containers. Manage multiple coding agents locally in isolated Docker containers. Access them from your phone with Tailscale. All private.

[![codecov](https://codecov.io/gh/caic-xyz/caic/graph/badge.svg?token=VB9D2PKPCC)](https://codecov.io/gh/caic-xyz/caic)

## Installation

Run caic and Docker on the same machine. Docker Desktop on the Mac running
caic is a local setup. Remote Docker engines are unsupported, including
connections through a remote Docker context or a remote `DOCKER_HOST`.

```bash
curl -fsSL https://caic.xyz/install.sh | bash
```

### From source

```bash
go install github.com/caic-xyz/caic/backend/cmd/caic@latest
```

## Documentation

🔥 Full documentation is at [docs.caic.xyz](https://docs.caic.xyz/caic/) 🔥

## Contributing

Development requires Node.js 26 and pnpm 12. See [DEV.md](DEV.md).

Made with ❤️ by [Marc-Antoine Ruel](https://maruel.ca). Contributions are very appreciated! Thanks in advance! 🙏
