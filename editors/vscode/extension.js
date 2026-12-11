const vscode = require('vscode');
const { LanguageClient, State, TransportKind } = require('vscode-languageclient/node');
const path = require('path');
const fs = require('fs');
const os = require('os');
const { execFile } = require('child_process');
const { promisify } = require('util');

const run = promisify(execFile);
const windows = process.platform === 'win32';
const suffix = windows ? '.exe' : '';
const serverName = 'luxo-lsp' + suffix;
const installTarget = 'github.com/light-speak/luxo/cmd/luxo-lsp@latest';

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

async function activate(context) {
    activation = new AbortController();
    const { signal } = activation;
    const outputChannel = vscode.window.createOutputChannel('Luxo Language Server');
    context.subscriptions.push(outputChannel);

    try {
        const binary = await findLspBinary(signal, outputChannel);
        if (signal.aborted) return;

        const watchers = ['**/*.luxo', '**/luxo.cache.json'].map((glob) =>
            vscode.workspace.createFileSystemWatcher(glob)
        );
        context.subscriptions.push(...watchers);

        const serverOptions = { command: binary, transport: TransportKind.stdio };
        const clientOptions = {
            documentSelector: [{ scheme: 'file', language: 'luxo' }],
            outputChannel,
            synchronize: { fileEvents: watchers },
        };

        outputChannel.appendLine('LSP binary: ' + binary);
        client = new LanguageClient('luxo', 'Luxo Language Server', serverOptions, clientOptions);
        await client.start();
        if (!signal.aborted) outputChannel.appendLine('Luxo LSP started');
    } catch (error) {
        if (signal.aborted) return;
        client = undefined;
        outputChannel.appendLine('Luxo LSP failed: ' + error);
        vscode.window.showErrorMessage('Luxo: could not start the language server. ' +
            error.message.split('\n')[0] + ' See the Luxo Language Server output for details.');
    }
}

async function deactivate() {
    activation?.abort();
    const activeClient = client;
    client = undefined;
    if (!activeClient) return;

    if (activeClient.state === State.Starting) {
        // start() returns the pending initialization when the client is already starting.
        try {
            await activeClient.start();
        } catch {
            return;
        }
    }
    if (activeClient.state === State.Running) await activeClient.stop();
}

module.exports = { activate, deactivate };
