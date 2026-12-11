# Luxo Language Support

Syntax highlighting and language support for `.luxo` files.

## Features

- Syntax highlighting for Luxo declarations, expressions, and directives
- Auto-closing brackets, parentheses, and strings
- Code folding
- Comment toggling (Ctrl+/)
- Language server diagnostics, completion, hover, definitions, references, formatting, and inlay hints

## Language server

Open a `.luxo` file to start the language server. The extension looks for
`luxo-lsp` (`luxo-lsp.exe` on Windows) on `PATH` and in Go's install
directory, including a custom `GOBIN`. If the server is missing and Go
is on `PATH`, the extension installs it with `go install`.

Set `luxo.lsp.path` to an absolute executable path to use a specific
server. Workspace overrides require a trusted workspace. In a remote
workspace, the path and Go installation apply to the extension host.

Open **Output → Luxo Language Server** for installation and startup
details. If VS Code was open when you changed `PATH` or `GOBIN`,
restart VS Code to pick up the new environment.
