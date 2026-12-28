const vscode = require('vscode');
const { CloseAction, LanguageClient, State, TransportKind } = require('vscode-languageclient/node');
const path = require('path');
const fs = require('fs');
const os = require('os');
const { execFile } = require('child_process');
const { promisify } = require('util');
const { luxoCoreVersion } = require('./package.json');

const run = promisify(execFile);
const windows = process.platform === 'win32';
const suffix = windows ? '.exe' : '';
const serverName = 'luxo-lsp' + suffix;
const installTarget = 'github.com/light-speak/luxo/cmd/luxo-lsp@v' + luxoCoreVersion;
const applyQuickFix = 'luxo.applyQuickFix';

let activation;
let client;

function isAbsolute(file) {
    return path.isAbsolute(file) && (!windows || path.parse(file).root.length > 1);
}

function isExecutable(file) {
    try {
        if (!fs.statSync(file).isFile()) return false;
        fs.accessSync(file, fs.constants.X_OK);
        return true;
    } catch {
        return false;
    }
}

function findExecutable(directories, name) {
    for (const directory of directories) {
        if (!directory || !isAbsolute(directory)) continue;
        const candidate = path.join(directory, name);
        if (isExecutable(candidate)) return candidate;
    }
}

function pathDirectories() {
    const env = process.env;
    const key = windows ? Object.keys(env).find((name) => name.toUpperCase() === 'PATH') : 'PATH';
    return (env[key] || '').split(path.delimiter).map((directory) =>
        windows ? directory.replace(/^"(.*)"$/, '$1') : directory
    );
}

function goInstallDirectory(env) {
    if (env.GOBIN) return env.GOBIN;
    const [first] = (env.GOPATH || '').split(path.delimiter);
    if (first && isAbsolute(first)) return path.join(first, 'bin');
}

async function findLspBinary(signal, outputChannel) {
    const configured = vscode.workspace.getConfiguration('luxo').get('lsp.path', '');
    if (configured && configured !== 'luxo-lsp' && configured !== serverName) {
        if (isAbsolute(configured) && isExecutable(configured)) return configured;
        throw new Error('Set luxo.lsp.path to an absolute path to an executable language server: ' + configured);
    }

    const directories = pathDirectories();
    const onPath = findExecutable(directories, serverName);
    if (onPath) return onPath;
    const goBin = process.env.GOBIN;
    const inGoBin = findExecutable([goBin], serverName);
    if (inGoBin) return inGoBin;

    const home = os.homedir();
    const go = findExecutable(directories, 'go' + suffix);
    const locations = [path.join(home, 'go', 'bin')];
    if (!goBin) locations.unshift(goInstallDirectory(process.env));
    if (!windows) locations.push('/usr/local/go/bin');

    let goEnv;
    if (go) {
        try {
            const { stdout } = await run(go, ['env', '-json', 'GOBIN', 'GOPATH', 'GOHOSTOS', 'GOHOSTARCH'], {
                cwd: home, encoding: 'utf8', timeout: 10000, windowsHide: true, signal,
            });
            goEnv = JSON.parse(stdout);
        } catch (error) {
            if (signal.aborted) return;
            outputChannel.appendLine('Could not read Go environment: ' + error);
        }
    }

    const directory = goEnv && goInstallDirectory(goEnv);
    const installed = findExecutable([directory, ...locations], serverName);
    if (installed) return installed;
    if (!go) throw new Error('Install Go and add it to PATH, or set luxo.lsp.path to an existing executable.');
    if (!directory || !isAbsolute(directory)) {
        throw new Error('Could not determine the Go install directory. Check go env GOBIN GOPATH.');
    }
    return installLspBinary(go, goEnv, directory, home, signal);
}

async function installLspBinary(go, goEnv, directory, home, signal) {
    vscode.window.showInformationMessage('Luxo: installing language server...');
    await run(go, ['install', installTarget], {
        cwd: home, encoding: 'utf8', timeout: 120000, windowsHide: true, signal,
        env: { ...process.env, GOBIN: directory, GOOS: goEnv.GOHOSTOS, GOARCH: goEnv.GOHOSTARCH },
    });
    if (signal.aborted) return;
    const binary = path.join(directory, serverName);
    if (!isExecutable(binary)) {
        throw new Error('Go reported a successful install, but no executable was found at ' + binary);
    }
    return binary;
}

function activate(context) {
    activation = new AbortController();
    const outputChannel = vscode.window.createOutputChannel('Luxo Language Server');
    context.subscriptions.push(outputChannel);
    // VS Code can only deactivate an extension after its activation has finished.
    void startClient(context, activation.signal, outputChannel);
}

function quickFixMiddleware(context, signal) {
    const pending = new WeakMap();
    let nextID = 0;
    context.subscriptions.push(vscode.commands.registerCommand(applyQuickFix, (uri, id) => {
        if (signal.aborted) return;
        const editor = vscode.window.visibleTextEditors.find(({ document }) => document.uri.toString() === uri);
        if (!editor) return;
        const batch = pending.get(editor.document);
        if (batch?.version !== editor.document.version) return;
        const edit = batch.edits.get(id);
        if (!edit) return;
        batch.edits.delete(id);
        return editor.edit((builder) => builder.replace(edit.range, edit.newText));
    }));

    return {
        async provideCodeActions(document, range, actionContext, token, next) {
            const actions = await next(document, range, actionContext, token);
            if (!actions || signal.aborted || token.isCancellationRequested) return;
            const uri = document.uri.toString();
            const batch = { version: document.version, edits: new Map() };
            pending.set(document, batch);
            return actions.filter((action) => {
                if (!action.data?.luxoQuickFix) return true;
                if (action.data.uri !== uri || action.data.version !== batch.version) return false;
                const entries = action.edit?.entries();
                if (entries?.length !== 1 || entries[0][0].toString() !== uri || entries[0][1].length !== 1) return false;

                // The language client's CodeAction converter drops the edit's version.
                // TextEditor.edit applies against the document checked at execution time.
                const id = ++nextID;
                batch.edits.set(id, entries[0][1][0]);
                action.edit = undefined;
                action.command = { title: action.title, command: applyQuickFix, arguments: [uri, id] };
                return true;
            });
        },
    };
}

async function startClient(context, signal, outputChannel) {
    try {
        const binary = await findLspBinary(signal, outputChannel);
        if (signal.aborted) return;

        const watchers = ['**/*.luxo', '**/luxo.cache.json', '**/luxo.lock', '**/go.mod'].map((glob) =>
            vscode.workspace.createFileSystemWatcher(glob)
        );
        context.subscriptions.push(...watchers);

        const serverOptions = { command: binary, transport: TransportKind.stdio };
        const clientOptions = {
            documentSelector: [{ scheme: 'file', language: 'luxo' }],
            outputChannel,
            synchronize: { fileEvents: watchers },
            middleware: quickFixMiddleware(context, signal),
        };

        outputChannel.appendLine('LSP binary: ' + binary);
        client = new LuxoLanguageClient('luxo', 'Luxo Language Server', serverOptions, clientOptions);
        await client.start();
        if (!signal.aborted) outputChannel.appendLine('Luxo LSP started');
    } catch (error) {
        if (signal.aborted) return;
        client = undefined;
        outputChannel.appendLine('Luxo LSP failed: ' + error);
        vscode.window.showErrorMessage('Luxo: could not start the language server. ' +
            String(error?.message ?? error).split('\n')[0] + ' See the Luxo Language Server output for details.');
    }
}

class LuxoLanguageClient extends LanguageClient {
    error(...args) {
        if (!this.closing) super.error(...args);
    }

    async stop(timeout) {
        // Version 9 calls stop() without awaiting it on initialization failure.
        // It schedules child cleanup but rejects protocol shutdown while starting.
        const starting = this.state === State.Starting;
        try {
            await super.stop(timeout);
        } catch (error) {
            if (!starting) throw error;
        }
    }

    async close() {
        this.closing = true;
        this.clientOptions.initializationFailedHandler = () => false;
        this.clientOptions.errorHandler.closed = () => ({ action: CloseAction.DoNotRestart, handled: true });
        if (this.state === State.Starting) {
            // start() returns the pending initialization, including during automatic restarts.
            const pending = this.start();
            await waitForStartup(pending, 500);
            if (this.state === State.Starting) {
                await this.dispose();
                // Keep the host alive for the client's delayed (2 s) process cleanup.
                await waitForStartup(pending, 2500);
                if (this.state === State.Running) await this.stop(1000);
                return;
            }
        }
        if (this.state !== State.Stopped) await this.dispose();
    }
}

async function waitForStartup(pending, timeout) {
    let timer;
    try {
        await Promise.race([pending, new Promise((resolve) => { timer = setTimeout(resolve, timeout); })]);
    } catch {
        // The startup path already handles initialization errors.
    } finally {
        clearTimeout(timer);
    }
}

async function deactivate() {
    activation?.abort();
    activation = undefined;
    const activeClient = client;
    client = undefined;
    await activeClient?.close();
}

module.exports = { activate, deactivate };
