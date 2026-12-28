# Luxo Language Support

Syntax highlighting and language support for `.luxo` files.

## Features

- Syntax highlighting for Luxo declarations, expressions, and directives
- Auto-closing brackets, parentheses, and strings
- Code folding
- Comment toggling (Ctrl+/)
- Language server diagnostics, completion, hover, definitions, references, formatting, inlay hints, and quick fixes

## Examples

Open [the membership example](examples/membership/origin/main/membership.luxo) to see
how `@by(localField -> targetField)` and `@via(memberships.team)` connect models.
On `Membership`, `@unique(fields: [accountId, teamId])` prevents an account from
joining the same team twice. Type `@uni` on a model for the field list or on
a field for a single-column constraint. The example also shows an explicit `if !allowed { throw ... }`
guard, a nullable `?: throw` guard, and parenthesized Elvis and logical
operands in a `when` condition. The [language demo](examples/demo.luxo)
covers the rest of the syntax.

Replace `blocked !: throw ...` with `if blocked { throw ... }`. For non-null
Boolean values, replace `allowed ?: throw ...` with `if !allowed { throw ... }`.
Use `?: throw` to check a nullable value, and group Elvis with parentheses
when mixing it with logical or comparison operators.

On a model field, type `@` to see relevant directives. Within a relation,
use **Trigger Suggest** on either side of `->` or after the dot in
`@via(memberships.)`. **Go to Definition** follows each field to its
declaration. **Find All References** includes its uses in relation paths.

Hover over `@encrypt` to see the key configuration and the command for
checking existing rows. The generated API can still return decrypted values.
Add `@hidden` to exclude a field from responses.

## Language server

Open a `.luxo` file to start the language server. The extension looks for
`luxo-lsp` (`luxo-lsp.exe` on Windows) on `PATH` and in Go's install
directory, including a custom `GOBIN`. If the server is missing and Go
is on `PATH`, extension 0.4.0 installs the matching Beta.3 server once the core
tag is available. Use Go 1.27.4 or later.

```sh
go install github.com/light-speak/luxo/cmd/luxo-lsp@v1.0.0-beta.3
```

For an earlier installation, run the same command to install the matching
server. Reload the VS Code window and check the executable path in **Output
→ Luxo Language Server**. If an earlier path takes precedence, set
`luxo.lsp.path` to the absolute path of the new executable. Workspace
overrides require a trusted workspace. In a remote workspace, the path and
Go installation apply to the extension host.

Before the tag is available, build the language server from the same Luxo checkout
as the extension. From the repository root, run `go build -o ./luxo-lsp ./cmd/luxo-lsp`
(use `./luxo-lsp.exe` on Windows), set `luxo.lsp.path` to the resulting absolute path,
and reload the VS Code window. An existing server is never overwritten.

Open **Output → Luxo Language Server** for installation and startup
details. If VS Code was open when you changed `PATH` or `GOBIN`,
restart VS Code to pick up the new environment.

## Diagnostics and quick fixes

The editor shares source diagnostics and locations with `luxo check`. Use
`luxo check --json` for structured output or `luxo check --base-lock <file>` to
compare against an explicitly selected v3 lock in CI. The editor checks the
project's `luxo.lock` on open and save and when it observes a source or lock
change. If a project or module is named `origin`, the editor also watches
`go.mod` and `luxo.cache.json` to keep open files associated with the correct
project. The Problems panel shows the affected wire methods for a breaking change.

Available quick fixes appear in the editor's lightbulb menu. A fix replaces one
unambiguous source range, such as a fullwidth colon or comma used as Luxo syntax.
A legacy two-key mapping such as `@by(id, authorId)` can be changed to
`@by(authorId -> id)` when the names and argument order are unambiguous.
Comments inside the mapping, Boolean guard polarity, grouping, names,
defaults, and wire contracts require manual review.
