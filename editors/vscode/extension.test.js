const assert = require('node:assert/strict');
const { spawn } = require('node:child_process');
const { once } = require('node:events');
const fs = require('node:fs');
const path = require('node:path');
const { test } = require('node:test');
const { pathToFileURL } = require('node:url');
const { promisify } = require('node:util');
const vm = require('node:vm');

const manifest = require('./package.json');
const extensionSource = fs.readFileSync(path.join(__dirname, 'extension.js'), 'utf8');
const State = { Stopped: 1, Running: 2, Starting: 3 };
const CloseAction = { Restart: 1, DoNotRestart: 2 };

function fixture({
    platform = 'linux', env = {}, configured = '', files = [], directories = [],
    goEnv = {}, goEnvError, install, start, stopError, home = platform === 'win32' ? 'C:\\Users\\dev' : '/home/dev',
} = {}) {
    const fsPaths = platform === 'win32' ? path.win32 : path.posix;
    const executableFiles = new Set(files);
    const calls = [];
    const errors = [];
    const watchers = [];
    const lines = [];
    const clients = [];
    const commands = new Map();
    const editors = [];
    const context = { subscriptions: [] };

    function runGo(args) {
        if (args[0] === 'env') {
            assert.deepEqual(args, ['env', '-json', 'GOBIN', 'GOPATH', 'GOHOSTOS', 'GOHOSTARCH']);
            if (goEnvError) {
                if (typeof goEnvError === 'function') return goEnvError();
                throw goEnvError;
            }
            return JSON.stringify(goEnv);
        }
        assert.deepEqual(args, ['install', 'github.com/light-speak/luxo/cmd/luxo-lsp@v' + manifest.luxoCoreVersion]);
        assert.ok(install, 'Go installation should be expected');
        return install(executableFiles);
    }

    function hasExecutable(file) {
        if (!executableFiles.has(file)) throw new Error('ENOENT or EACCES: ' + file);
    }

    const mocks = {
        './package.json': manifest,
        vscode: {
            commands: {
                registerCommand(name, handler) {
                    commands.set(name, handler);
                    return { dispose() { this.disposed = true; commands.delete(name); } };
                },
            },
            workspace: {
                getConfiguration: () => ({ get: () => configured }),
                createFileSystemWatcher: (glob) => {
                    const watcher = { glob, dispose() { this.disposed = true; } };
                    watchers.push(watcher);
                    return watcher;
                },
            },
            window: {
                visibleTextEditors: editors,
                createOutputChannel: () => ({
                    appendLine: (line) => lines.push(line),
                    dispose() { this.disposed = true; },
                }),
                showInformationMessage() {},
                showErrorMessage: (message) => errors.push(message),
            },
        },
        'vscode-languageclient/node': {
            LanguageClient: class {
                constructor(_id, _name, serverOptions, clientOptions) {
                    clients.push(this);
                    this.command = serverOptions.command;
                    this.watchers = clientOptions.synchronize.fileEvents;
                    this.clientOptions = { errorHandler: { closed: () => ({ action: CloseAction.Restart }) }, ...clientOptions };
                    this.state = State.Stopped;
                }
                start() {
                    if (this.state === State.Starting) return this.starting;
                    this.state = State.Starting;
                    this.starting = this.initialize();
                    return this.starting;
                }
                async initialize() {
                    try {
                        if (start) await start();
                        this.state = State.Running;
                    } catch (error) {
                        this.state = State.Stopped;
                        throw error;
                    }
                }
                async stop() {
                    if (this.state === State.Starting) throw new Error('client is still starting');
                    assert.equal(this.state, State.Running, 'the language client only stops a running connection');
                    if (stopError) throw stopError;
                    this.stopped = true;
                    this.state = State.Stopped;
                }
                async dispose() {
                    this.disposed = true;
                    await this.stop();
                }
                error(message) { errors.push(message); }
            },
            State, CloseAction,
            TransportKind: { stdio: 0 },
        },
        path: fsPaths,
        os: { homedir: () => home },
        fs: {
            constants: fs.constants,
            statSync(file) {
                if (directories.includes(file)) return { isFile: () => false };
                hasExecutable(file);
                return { isFile: () => true };
            },
            accessSync: hasExecutable,
        },
        util: { promisify },
        child_process: {
            execFile(command, args, options, callback) {
                calls.push({ command, args: Array.from(args), options });
                try {
                    Promise.resolve(runGo(Array.from(args))).then(
                        (stdout) => callback(null, stdout || '', ''),
                        (error) => callback(error),
                    );
                } catch (error) {
                    callback(error);
                }
            },
        },
    };
    mocks.child_process.execFile[promisify.custom] = (file, args, options) => new Promise((resolve, reject) => {
        mocks.child_process.execFile(file, args, options, (error, stdout, stderr) => {
            if (error) reject(error);
            else resolve({ stdout, stderr });
        });
    });

    const sandbox = {
        module: { exports: {} },
        process: { platform, env },
        AbortController,
        setTimeout, clearTimeout,
        require(name) {
            assert.ok(Object.hasOwn(mocks, name), 'unexpected dependency: ' + name);
            return mocks[name];
        },
    };
    vm.runInNewContext(extensionSource, sandbox, { filename: path.join(__dirname, 'extension.js') });
    const { activate: hostActivate, deactivate } = sandbox.module.exports;
    // Give the in-memory Go and language client callbacks one turn to finish.
    async function activate(context) {
        await hostActivate(context);
        await new Promise((resolve) => setImmediate(resolve));
    }
    return { activate, hostActivate, deactivate, context, calls, errors, watchers, lines, clients, commands, editors };
}

test('starts a configured absolute executable and disposes the output and watchers', async () => {
    const configured = '/configured with spaces/luxo-lsp';
    const testExtension = fixture({ configured, files: [configured] });
    await testExtension.activate(testExtension.context);
    const [client] = testExtension.clients;
    assert.equal(client.command, configured);
    assert.deepEqual(testExtension.watchers.map((watcher) => watcher.glob), [
        '**/*.luxo', '**/luxo.cache.json', '**/luxo.lock', '**/go.mod',
    ]);
    assert.deepEqual(Array.from(client.watchers), testExtension.watchers);
    assert.equal(testExtension.context.subscriptions.length, 2 + testExtension.watchers.length);
    assert.deepEqual(testExtension.calls, []);
    await testExtension.deactivate();
    assert.equal(client.stopped, true);
    for (const disposable of testExtension.context.subscriptions) {
        disposable.dispose();
        assert.equal(disposable.disposed, true);
    }
});

test('applies only the server quick fix from the current document version', async () => {
    const configured = '/bin/luxo-lsp';
    const host = fixture({ configured, files: [configured] });
    await host.activate(host.context);
    const middleware = host.clients[0].clientOptions.middleware;
    const uri = { toString: () => 'file:///origin/shop.luxo' };
    const document = { uri, version: 7 };
    const range = { start: { line: 0, character: 13 }, end: { line: 0, character: 14 } };
    const accepted = [];
    host.editors.push({
        document,
        edit: async (callback) => {
            callback({ replace: (selected, replacement) => accepted.push([selected, replacement]) });
            return true;
        },
    });
    const original = () => ({
        title: 'Replace fullwidth colon',
        data: { luxoQuickFix: true, uri: uri.toString(), version: 7 },
        edit: { entries: () => [[uri, [{ range, newText: ':' }]]] },
    });
    const [action] = await middleware.provideCodeActions(document, range, {}, {}, async () => [original()]);
    assert.equal(action.edit, undefined);
    const execute = host.commands.get(action.command.command);
    assert.ok(execute);
    await execute(...action.command.arguments);
    assert.deepEqual(accepted, [[range, ':']]);
    await execute(...action.command.arguments);
    assert.equal(accepted.length, 1);

    const [staleAction] = await middleware.provideCodeActions(document, range, {}, {}, async () => [original()]);
    document.version++;
    await execute(...staleAction.command.arguments);
    assert.equal(accepted.length, 1);
    const staleResponse = await middleware.provideCodeActions(document, range, {}, {}, async () => [original()]);
    assert.equal(staleResponse.length, 0);
    await host.deactivate();
});

test('finds Windows .exe files on quoted, mixed-case PATH without running Go', async () => {
    const lsp = 'C:\\My Tools\\bin\\luxo-lsp.exe';
    const testExtension = fixture({
        platform: 'win32', env: { Path: ';"C:\\My Tools\\bin";relative\\bin' },
        files: [lsp],
    });
    await testExtension.activate(testExtension.context);
    assert.equal(testExtension.clients[0]?.command, lsp);
    assert.deepEqual(testExtension.calls, []);
});

test('starts a Windows executable installed into the effective GOBIN', async () => {
    const go = 'C:\\Program Files\\Go\\bin\\go.exe';
    const dir = 'D:\\custom tools';
    const lsp = dir + '\\luxo-lsp.exe';
    const testExtension = fixture({
        platform: 'win32',
        env: { Path: 'C:\\Program Files\\Go\\bin', GOOS: 'linux', GOARCH: 'arm64' },
        files: [go],
        goEnv: { GOBIN: dir, GOPATH: 'C:\\ignored;D:\\second', GOHOSTOS: 'windows', GOHOSTARCH: 'amd64' },
        install: (files) => { files.add(lsp); },
    });
    await testExtension.activate(testExtension.context);
    assert.equal(testExtension.clients[0]?.command, lsp);
    assert.deepEqual(testExtension.calls.map((call) => call.command), [go, go]);
    assert.equal(testExtension.calls[1].options.env.GOOS, 'windows');
    assert.equal(testExtension.calls[1].options.env.GOARCH, 'amd64');
    assert.equal(testExtension.calls[1].options.env.GOBIN, dir);
    assert.deepEqual(testExtension.errors, []);
});

test('starts an installed copy in the GOBIN configured through go env', async () => {
    const lsp = '/custom Go bin/luxo-lsp';
    const testExtension = fixture({
        platform: 'darwin', env: { PATH: '/tools/bin' },
        files: ['/tools/bin/go', lsp],
        goEnv: { GOBIN: '/custom Go bin', GOPATH: '/unused', GOHOSTOS: 'darwin', GOHOSTARCH: 'arm64' },
    });
    await testExtension.activate(testExtension.context);
    assert.equal(testExtension.clients[0]?.command, lsp);
    assert.equal(testExtension.calls.length, 1);
});

test('uses the first go env GOPATH entry for installation when GOBIN is empty', async () => {
    const lsp = '/first Go workspace/bin/luxo-lsp';
    const testExtension = fixture({
        env: { PATH: '/usr/bin' }, files: ['/usr/bin/go'],
        goEnv: { GOBIN: '', GOPATH: '/first Go workspace:/second', GOHOSTOS: 'linux', GOHOSTARCH: 'amd64' },
        install: (files) => { files.add(lsp); },
    });
    await testExtension.activate(testExtension.context);
    assert.equal(testExtension.clients[0]?.command, lsp);
});

test('finds an existing copy via environment GOBIN with Go absent', async () => {
    const lsp = '/custom/bin/luxo-lsp';
    const testExtension = fixture({ env: { GOBIN: '/custom/bin' }, files: [lsp] });
    await testExtension.activate(testExtension.context);
    assert.equal(testExtension.clients[0]?.command, lsp);
    assert.deepEqual(testExtension.calls, []);
});

test('finds an existing GOBIN executable without querying Go', async () => {
    const lsp = 'C:\\Go binaries\\luxo-lsp.exe';
    const testExtension = fixture({
        platform: 'win32', env: { Path: 'C:\\tools', GOBIN: 'C:\\Go binaries' },
        files: ['C:\\tools\\go.exe', lsp], goEnvError: new Error('Go unavailable'),
    });
    await testExtension.activate(testExtension.context);
    assert.equal(testExtension.clients[0].command, lsp);
    assert.deepEqual(testExtension.calls, []);
});

test('locates the standard home install when the shell PATH has no Go', async () => {
    const lsp = 'C:\\Users\\dev\\go\\bin\\luxo-lsp.exe';
    const testExtension = fixture({ platform: 'win32', files: [lsp] });
    await testExtension.activate(testExtension.context);
    assert.equal(testExtension.clients[0]?.command, lsp);
});

test('uses an existing home binary if Go environment discovery fails', async () => {
    const lsp = '/home/dev/go/bin/luxo-lsp';
    const testExtension = fixture({
        configured: 'luxo-lsp', env: { PATH: '/tools' },
        files: ['/tools/go', lsp], goEnvError: new Error('go env timed out'),
    });
    await testExtension.activate(testExtension.context);
    assert.equal(testExtension.clients[0]?.command, lsp);
    assert.match(testExtension.lines.join(), /go env timed out/);
    assert.deepEqual(testExtension.errors, []);
});

test('reports an invalid Go install directory before attempting installation', async () => {
    const testExtension = fixture({
        env: { PATH: '/tools' }, files: ['/tools/go'],
        goEnv: { GOBIN: 'relative/bin', GOPATH: '/go' },
    });
    await testExtension.activate(testExtension.context);
    assert.equal(testExtension.clients.length, 0);
    assert.equal(testExtension.calls.length, 1);
    assert.match(testExtension.errors.join(), /Go install directory/);
});

test('reports a bad configured path rather than silently starting another program', async () => {
    const testExtension = fixture({
        configured: '/removed/luxo-lsp', env: { PATH: '/tools' }, files: ['/tools/luxo-lsp'],
    });
    await testExtension.activate(testExtension.context);
    assert.equal(testExtension.clients.length, 0);
    assert.match(testExtension.errors.join(), /luxo\.lsp\.path/);
});

test('skips a directory named luxo-lsp on PATH', async () => {
    const lsp = '/second/luxo-lsp';
    const testExtension = fixture({
        env: { PATH: '/first:/second' }, files: [lsp], directories: ['/first/luxo-lsp'],
    });
    await testExtension.activate(testExtension.context);
    assert.equal(testExtension.clients[0]?.command, lsp);
});

test('reports the expected executable when Go succeeds without producing it', async () => {
    const testExtension = fixture({
        env: { PATH: '/tools' }, files: ['/tools/go'],
        goEnv: { GOBIN: '/custom Go bin', GOHOSTOS: 'linux', GOHOSTARCH: 'amd64' },
        install() {},
    });
    await testExtension.activate(testExtension.context);
    assert.equal(testExtension.clients.length, 0);
    assert.match(testExtension.errors.join(), /\/custom Go bin\/luxo-lsp/);
});

test('reports missing Go and skips relative entries in PATH', async () => {
    const testExtension = fixture({
        env: { PATH: ':relative:.' }, files: ['luxo-lsp', 'relative/luxo-lsp'],
    });
    await testExtension.activate(testExtension.context);
    assert.equal(testExtension.clients.length, 0);
    assert.match(testExtension.errors.join(), /Go.*PATH/);
});

test('logs installation errors and surfaces startup errors to the user', async () => {
    const installation = fixture({
        env: { PATH: '/tools' }, files: ['/tools/go'],
        goEnv: { GOBIN: '/target', GOHOSTOS: 'linux', GOHOSTARCH: 'amd64' },
        install() { throw new Error('go install failed'); },
    });
    await installation.activate(installation.context);
    assert.match(installation.lines.join(), /go install failed/);
    assert.match(installation.errors.join(), /install/);

    const launch = fixture({
        configured: '/tools/luxo-lsp', files: ['/tools/luxo-lsp'],
        start() { throw new Error('server exited'); },
    });
    await launch.activate(launch.context);
    assert.match(launch.lines.join(), /server exited/);
    assert.match(launch.errors.join(), /start/);
});

test('reports non-Error startup rejections without exposing multiline details in the popup', async () => {
    const testExtension = fixture({
        configured: '/tools/luxo-lsp', files: ['/tools/luxo-lsp'],
        start: () => Promise.reject('startup failed\nextra details'),
    });
    await testExtension.activate(testExtension.context);
    assert.match(testExtension.lines.join(), /extra details/);
    assert.match(testExtension.errors.join(), /startup failed/);
    assert.doesNotMatch(testExtension.errors.join(), /extra details/);
});

test('forwards active client errors and propagates a running server shutdown failure', async () => {
    const stopError = new Error('shutdown failed');
    const testExtension = fixture({
        configured: '/tools/luxo-lsp', files: ['/tools/luxo-lsp'], stopError,
    });
    await testExtension.activate(testExtension.context);
    testExtension.clients[0].error('server error');
    assert.deepEqual(testExtension.errors, ['server error']);
    await assert.rejects(testExtension.deactivate(), stopError);
});

test('activation finishes during installation so the host can abort it on shutdown', async () => {
    let finishInstall;
    let beginInstall;
    const installing = new Promise((resolve) => { beginInstall = resolve; });
    const testExtension = fixture({
        env: { PATH: '/tools' }, files: ['/tools/go'],
        goEnv: { GOBIN: '/target', GOHOSTOS: 'linux', GOHOSTARCH: 'amd64' },
        install(files) {
            return new Promise((resolve) => {
                finishInstall = () => { files.add('/target/luxo-lsp'); resolve(''); };
                beginInstall();
            });
        },
    });
    const activation = testExtension.hostActivate(testExtension.context);
    assert.equal(activation, undefined, 'activation must not wait for the installation');
    await installing;
    assert.ok(finishInstall, 'async installation should have started');
    await testExtension.deactivate();
    assert.equal(testExtension.calls[1].options.signal.aborted, true);
    finishInstall();
    await new Promise((resolve) => setImmediate(resolve));
    assert.deepEqual(testExtension.clients, []);
    assert.deepEqual(testExtension.errors, []);
});

test('deactivation suppresses an aborted Go environment query', async () => {
    let failQuery;
    const testExtension = fixture({
        env: { PATH: '/tools' }, files: ['/tools/go'],
        goEnvError: () => new Promise((_resolve, reject) => { failQuery = reject; }),
    });
    const activation = testExtension.activate(testExtension.context);
    await testExtension.deactivate();
    assert.equal(testExtension.calls[0].options.signal.aborted, true);
    failQuery(new Error('aborted'));
    await activation;
    assert.deepEqual(testExtension.lines, []);
    assert.deepEqual(testExtension.errors, []);
});

test('deactivation during client startup suppresses the late rejection', async () => {
    let beginStart;
    let failStart;
    const starting = new Promise((resolve) => { beginStart = resolve; });
    const testExtension = fixture({
        configured: '/tools/luxo-lsp', files: ['/tools/luxo-lsp'],
        start: () => new Promise((_resolve, reject) => {
            failStart = reject;
            beginStart();
        }),
    });
    const activation = testExtension.activate(testExtension.context);
    await starting;
    const deactivation = testExtension.deactivate();
    failStart(new Error('startup failed'));
    await Promise.all([activation, deactivation]);
    assert.equal(testExtension.clients[0].stopped, undefined);
    assert.deepEqual(testExtension.errors, []);
});

test('deactivation stops the client after an in-flight startup succeeds', async () => {
    let finishStart;
    const testExtension = fixture({
        configured: '/tools/luxo-lsp', files: ['/tools/luxo-lsp'],
        start: () => new Promise((resolve) => { finishStart = resolve; }),
    });
    const activation = testExtension.activate(testExtension.context);
    await Promise.resolve();
    const deactivation = testExtension.deactivate();
    assert.equal(testExtension.clients[0].stopped, undefined);
    finishStart();
    await Promise.all([activation, deactivation]);
    assert.equal(testExtension.clients[0].stopped, true);
    assert.ok(!testExtension.lines.includes('Luxo LSP started'));
    assert.deepEqual(testExtension.errors, []);
});

test('deactivation also waits for a language client restart in progress', async () => {
    let restarting = false;
    let finishRestart;
    const testExtension = fixture({
        configured: '/tools/luxo-lsp', files: ['/tools/luxo-lsp'],
        start: () => restarting ? new Promise((resolve) => { finishRestart = resolve; }) : undefined,
    });
    await testExtension.activate(testExtension.context);
    const client = testExtension.clients[0];
    client.state = State.Stopped;
    restarting = true;
    const restarted = client.start();
    const deactivation = testExtension.deactivate().catch((error) => error);
    await new Promise((resolve) => setImmediate(resolve));
    assert.equal(client.stopped, undefined);
    finishRestart();
    await restarted;
    assert.equal(await deactivation, undefined);
    assert.equal(client.stopped, true);
});

test('deactivation leaves an already disconnected client alone', async () => {
    const testExtension = fixture({ configured: '/tools/luxo-lsp', files: ['/tools/luxo-lsp'] });
    await testExtension.activate(testExtension.context);
    const client = testExtension.clients[0];
    client.state = State.Stopped;
    await testExtension.deactivate();
    assert.equal(client.stopped, undefined);
});

for (const outcome of ['exits', 'responds']) {
    test(`deactivation waits for a server that ${outcome} during delayed cleanup`, async (t) => {
        t.mock.timers.enable({ apis: ['setTimeout'] });
        const pending = Promise.withResolvers();
        const testExtension = fixture({
            configured: '/tools/luxo-lsp', files: ['/tools/luxo-lsp'], start: () => pending.promise,
        });
        await testExtension.activate(testExtension.context);
        const client = testExtension.clients[0];
        let closed = false;
        const closing = testExtension.deactivate().finally(() => { closed = true; });
        t.mock.timers.tick(499);
        await new Promise((resolve) => setImmediate(resolve));
        assert.equal(client.disposed, undefined);
        t.mock.timers.tick(1);
        await new Promise((resolve) => setImmediate(resolve));
        assert.equal(client.disposed, true);
        assert.equal(closed, false);
        if (outcome === 'responds') pending.resolve();
        else pending.reject(new Error('server exited after disposal'));
        await closing;
        assert.equal(client.state, State.Stopped);
        assert.equal(Boolean(client.stopped), outcome === 'responds');
        assert.deepEqual(testExtension.errors, []);
    });
}

test('deactivation releases a restart that never completes initialization', async (t) => {
    t.mock.timers.enable({ apis: ['setTimeout'] });
    let restarting = false;
    const testExtension = fixture({
        configured: '/tools/luxo-lsp', files: ['/tools/luxo-lsp'],
        start: () => restarting ? new Promise(() => {}) : undefined,
    });
    await testExtension.activate(testExtension.context);
    const client = testExtension.clients[0];
    client.state = State.Stopped;
    restarting = true;
    void client.start();
    assert.equal(client.clientOptions.errorHandler.closed().action, CloseAction.Restart);
    const closing = testExtension.deactivate();
    t.mock.timers.tick(500);
    await new Promise((resolve) => setImmediate(resolve));
    t.mock.timers.tick(2500);
    await closing;
    assert.equal(client.disposed, true);
    assert.equal(client.stopped, undefined);
    assert.equal(client.clientOptions.errorHandler.closed().action, CloseAction.DoNotRestart);
    assert.equal(client.clientOptions.initializationFailedHandler(new Error('closed')), false);
    // Version 9 also calls stop() without awaiting it when initialize fails.
    await client.stop();
    client.error('late initialization error');
    assert.deepEqual(testExtension.errors, []);
});

test('the packaged grammar marks the removed Boolean guard as invalid', () => {
    const grammar = JSON.parse(fs.readFileSync(path.join(__dirname, 'syntaxes', 'luxo.tmLanguage.json'), 'utf8'));
    function scope(operator) {
        return grammar.repository.operators.patterns.find(({match}) => new RegExp(match).test(operator))?.name;
    }
    assert.equal(scope('!:'), 'invalid.illegal.luxo');
    assert.equal(scope('!'), 'keyword.operator.not.luxo');
    assert.equal(scope('?:'), 'keyword.control.luxo');
});

test('the packaged grammar distinguishes relation mappings and paths', () => {
    const grammar = require('./syntaxes/luxo.tmLanguage.json');
    const relation = grammar.repository.directives.patterns.find(({ name }) => name === 'meta.directive.relation.luxo');
    assert.ok(relation);
    assert.match('@by (', new RegExp(relation.begin));
    assert.match('@via(', new RegExp(relation.begin));
    assert.doesNotMatch('@withAuth(', new RegExp(relation.begin));
    assert.match(')', new RegExp(relation.end));
    assert.equal(relation.beginCaptures['2'].name, 'entity.name.function.decorator.luxo');
    const scopes = new Map(relation.patterns.flatMap(({ name, match }) => match ? [[name, new RegExp(match, 'u')]] : []));
    assert.match('->', scopes.get('keyword.operator.mapping.luxo'));
    assert.match('.', scopes.get('punctuation.accessor.luxo'));
    assert.match('本地字段', scopes.get('variable.other.property.luxo'));
    assert.match(',', scopes.get('invalid.illegal.luxo'));
});

const vscodeSyntaxModules = process.env.LUXO_TEST_VSCODE_SYNTAX_MODULES;
test('VS Code tokenizes relations, explicit and nullable guards, and parenthesized when arms', {
    skip: !vscodeSyntaxModules,
}, async () => {
    const textmate = require(path.join(vscodeSyntaxModules, 'vscode-textmate'));
    const oniguruma = require(path.join(vscodeSyntaxModules, 'vscode-oniguruma'));
    await oniguruma.loadWASM(fs.readFileSync(path.join(vscodeSyntaxModules, 'vscode-oniguruma', 'release', 'onig.wasm')));
    const grammarPath = path.join(__dirname, 'syntaxes', 'luxo.tmLanguage.json');
    const grammar = textmate.parseRawGrammar(fs.readFileSync(grammarPath, 'utf8'), grammarPath);
    const registry = new textmate.Registry({
        onigLib: Promise.resolve({
            createOnigScanner: oniguruma.createOnigScanner,
            createOnigString: oniguruma.createOnigString,
        }),
        loadGrammar: async (scope) => scope === grammar.scopeName ? grammar : null,
    });
    const engine = await registry.loadGrammar(grammar.scopeName);
    let state = textmate.INITIAL;
    function check(line, expected) {
        const { tokens, ruleStack } = engine.tokenizeLine(line, state);
        state = ruleStack;
        for (const [fragment, scope] of expected) {
            const start = line.lastIndexOf(fragment);
            assert.ok(start >= 0, `${fragment} missing from ${line}`);
            const matching = tokens.find(({ startIndex, endIndex }) => startIndex <= start && endIndex >= start + fragment.length);
            assert.ok(matching?.scopes.includes(scope), `${fragment} in ${line}: ${JSON.stringify(tokens)}`);
        }
    }
    check('model Membership @unique(fields: [accountId, teamId]) {', [['unique', 'entity.name.function.decorator.luxo']]);
    check('memberships: [Membership] @by (', [['by', 'entity.name.function.decorator.luxo']]);
    check('  本地字段 -> accountId', [
        ['本地字段', 'variable.other.property.luxo'],
        ['->', 'keyword.operator.mapping.luxo'],
        ['accountId', 'variable.other.property.luxo'],
    ]);
    check(')', [[')', 'punctuation.definition.parameters.end.luxo']]);
    check('teams: [Team] @via(memberships.team)', [
        ['via', 'entity.name.function.decorator.luxo'],
        ['memberships', 'variable.other.property.luxo'],
        ['.', 'punctuation.accessor.luxo'],
        ['team', 'variable.other.property.luxo'],
    ]);
    check('memberships: [Membership] @by(id, accountId)', [[',', 'invalid.illegal.luxo']]);
    check('if !allowed { throw ReviewRequired }', [
        ['if', 'keyword.control.luxo'],
        ['!', 'keyword.operator.not.luxo'],
        ['throw', 'keyword.control.luxo'],
    ]);
    check('val account = Account.load(id) ?: throw error.NotFound', [
        ['?:', 'keyword.control.luxo'],
        ['throw', 'keyword.control.luxo'],
    ]);
    check('blocked !: throw ReviewRequired', [['!:', 'invalid.illegal.luxo']]);
    check('// blocked !: throw ReviewRequired', [['!:', 'comment.line.double-slash.luxo']]);
    check('val old = "!:"', [['!:', 'string.quoted.double.luxo']]);
    check('return when {', [['when', 'keyword.control.luxo']]);
    check('  score < 0 -> Decision.BLOCKED', [['->', 'keyword.control.luxo']]);
    check('  (score >= minimum) && (reviewed ?: false) -> Decision.READY', [
        ['(', 'punctuation.bracket.round.luxo'],
        ['>=', 'keyword.operator.comparison.luxo'],
        ['&&', 'keyword.operator.logical.luxo'],
        ['?:', 'keyword.control.luxo'],
        ['->', 'keyword.control.luxo'],
    ]);
    check('}', [['}', 'punctuation.bracket.curly.luxo']]);
    check('teams: [Team] @via(memberships.team', [['via', 'entity.name.function.decorator.luxo']]);
    check('}', [['}', 'punctuation.bracket.curly.luxo']]);
    check('api open(): Boolean', [['api', 'storage.type.luxo']]);
    for (const name of ['upsert', 'aggregate', 'raw', 'paginate']) {
        check(`Article.${name}()`, [[name, 'entity.name.function.luxo']]);
    }
    check('Article.groupBy { status }.select { count() }', [
        ['groupBy', 'support.function.luxo'],
        ['count', 'support.function.luxo'],
    ]);
    check('api listArticles(): [Article] @paginate', [['paginate', 'entity.name.function.decorator.luxo']]);
    state = textmate.INITIAL;
    const demo = fs.readFileSync(path.join(__dirname, 'examples', 'membership', 'origin', 'main', 'membership.luxo'), 'utf8');
    for (const line of demo.split('\n')) {
        const { tokens, ruleStack } = engine.tokenizeLine(line, state);
        state = ruleStack;
        assert.equal(tokens.some(({ scopes }) => scopes.includes('invalid.illegal.luxo')), false, line);
    }
});

test('the packaged grammar highlights continue as a control keyword', () => {
    const grammar = require('./syntaxes/luxo.tmLanguage.json');
    const control = grammar.repository.keywords.patterns.find((pattern) => pattern.name === 'keyword.control.luxo');
    assert.match('continue', new RegExp(control.match));
    const includes = grammar.patterns.map((pattern) => pattern.include);
    assert.ok(includes.indexOf('#keywords') < includes.indexOf('#function-calls'));
});

test('the extension restricts workspace launch paths and excludes tests from the VSIX', () => {
    const manifest = require('./package.json');
    assert.ok(manifest.capabilities.untrustedWorkspaces.restrictedConfigurations.includes('luxo.lsp.path'));
    const ignore = fs.readFileSync(path.join(__dirname, '.vscodeignore'), 'utf8');
    assert.match(ignore, /^extension\.test\.js$/m);
    for (const example of ['demo.luxo', 'luxo.cache.json', 'membership/origin/main/membership.luxo']) {
        assert.ok(ignore.split(/\r?\n/).includes('!examples/' + example));
        assert.ok(fs.statSync(path.join(__dirname, 'examples', example)).isFile());
    }
});

const lspBinary = process.env.LUXO_TEST_LSP_BINARY;
async function exchangeLsp(t, messages) {
    const server = spawn(lspBinary, [], { windowsHide: true });
    t.after(() => { if (server.exitCode === null) server.kill(); });
    const output = [];
    const diagnostics = [];
    server.stdout.on('data', (chunk) => output.push(chunk));
    server.stderr.on('data', (chunk) => diagnostics.push(chunk));
    const closed = once(server, 'close');
    server.stdin.end(messages.map((message) => {
        const payload = JSON.stringify({ jsonrpc: '2.0', ...message });
        return 'Content-Length: ' + Buffer.byteLength(payload) + '\r\n\r\n' + payload;
    }).join(''));
    const [code] = await closed;
    assert.equal(code, 0, Buffer.concat(diagnostics).toString());
    const responses = [];
    let bytes = Buffer.concat(output);
    while (bytes.length > 0) {
        const separator = bytes.indexOf('\r\n\r\n');
        assert.ok(separator > 0, 'LSP header terminator missing');
        const header = /^Content-Length: (\d+)$/.exec(bytes.subarray(0, separator).toString());
        assert.ok(header, 'stdout must contain only LSP protocol frames');
        const end = separator + 4 + Number(header[1]);
        assert.ok(end <= bytes.length, 'truncated LSP response');
        const message = JSON.parse(bytes.subarray(separator + 4, end));
        responses.push(message);
        bytes = bytes.subarray(end);
    }
    assert.match(Buffer.concat(diagnostics).toString(), /initialize/);
    return responses;
}

test('the built language server handles standalone files and escaped workspace paths over stdio', {
    skip: !lspBinary,
    timeout: 15000,
}, async (t) => {
    const root = fs.mkdtempSync(path.join(path.dirname(lspBinary), 'Luxo #1 %20-'));
    t.after(() => fs.rmSync(root, { recursive: true, force: true }));
    const origin = path.join(root, 'origin', 'main');
    fs.mkdirSync(origin, { recursive: true });
    const helper = path.join(origin, 'helper.luxo');
    fs.writeFileSync(helper, 'fn answer(): Int { return 42 }');
    const standalone = pathToFileURL(path.join(root, 'standalone.luxo')).href;
    const api = pathToFileURL(path.join(origin, 'api.luxo')).href;
    const open = (uri, text) => ({ method: 'textDocument/didOpen', params: {
        textDocument: { uri, text, languageId: 'luxo', version: 1 },
    } });
    const messages = [
        { id: 1, method: 'initialize', params: { capabilities: {} } },
        open(standalone, 'model User { name: String }'),
        { id: 2, method: 'textDocument/hover', params: {
            textDocument: { uri: standalone }, position: { line: 0, character: 7 },
        } },
        open(api, 'api value(): Int { return answer() }'),
        { id: 3, method: 'textDocument/definition', params: {
            textDocument: { uri: api }, position: { line: 0, character: 27 },
        } },
        { id: 4, method: 'shutdown' },
        { method: 'exit' },
    ];
    const responses = (await exchangeLsp(t, messages)).filter((message) => message.id !== undefined);
    assert.deepEqual(responses.map((response) => response.id), [1, 2, 3, 4]);
    assert.equal(responses[0].result.serverInfo.name, 'luxo-lsp');
    assert.equal(responses[0].result.capabilities.definitionProvider, true);
    assert.match(responses[1].result.contents.value, /model User/);
    assert.equal(responses[2].result.uri, pathToFileURL(helper).href);
    assert.equal(responses[3].result, null);
});

// Keep the developer-facing example on the real stdio path. JS string
// offsets and LSP characters both count UTF-16 code units.
test('the bundled example and new syntax use typed completions, hover, references and lint', {
    skip: !lspBinary,
    timeout: 15000,
}, async (t) => {
    const root = fs.mkdtempSync(path.join(path.dirname(lspBinary), 'Luxo syntax #1-'));
    t.after(() => fs.rmSync(root, { recursive: true, force: true }));
    const example = fs.readFileSync(path.join(__dirname, 'examples/membership/origin/main/membership.luxo'), 'utf8');
    const uri = pathToFileURL(path.join(root, 'origin', 'main', 'membership.luxo')).href;
    const open = (filename, text) => ({ method: 'textDocument/didOpen', params: {
        textDocument: { uri: filename, text, languageId: 'luxo', version: 1 },
    } });
    const at = (fragment, prefix) => {
        const start = example.indexOf(fragment);
        assert.ok(start >= 0, 'missing example fragment ' + fragment);
        const lines = example.slice(0, start + prefix.length).split('\n');
        return { line: lines.length - 1, character: lines.at(-1).length };
    };
    const query = (id, method, position, context) => ({
        id, method: 'textDocument/' + method, params: { textDocument: { uri }, position, context },
    });
    const by = '@by(teamId -> id)';
    const via = '@via(memberships.team)';
    const key = '@unique(fields: [accountId, teamId])';
    const invalid = pathToFileURL(path.join(root, 'legacy.luxo')).href;
    const legacy = 'api check(blocked: Boolean) { blocked !: throw error.Conflict }';
    const typing = pathToFileURL(path.join(root, 'typing.luxo')).href;
    const partial = 'model Team { id: Int @id }\nmodel U { teams: [Team] @vi }\nmodel Member @uni';
    const replies = await exchangeLsp(t, [
        { id: 1, method: 'initialize', params: { capabilities: {
            textDocument: { completion: { completionItem: { snippetSupport: true } } },
        } } },
        open(uri, example),
        query(2, 'completion', at(via, '@via(memberships.'), { triggerCharacter: '.' }),
        query(3, 'completion', at(by, '@by(teamId ->'), { triggerCharacter: '>' }),
        query(4, 'definition', at(via, '@via(memberships.t')),
        query(5, 'references', at(via, '@via(memberships.t'), { includeDeclaration: true }),
        query(6, 'hover', at(by, '@by(teamId -')),
        query(7, 'hover', at('?: false', '?')),
        query(8, 'completion', at(via, '@vi'), { triggerKind: 1 }),
        query(11, 'hover', at(key, '@uni')),
        query(12, 'completion', at(key, '@uni'), { triggerKind: 1 }),
        open(typing, partial),
        { id: 13, method: 'textDocument/completion', params: {
            textDocument: { uri: typing }, position: { line: 2, character: partial.split('\n')[2].length },
        } },
        { id: 9, method: 'textDocument/completion', params: {
            textDocument: { uri: typing }, position: { line: 1, character: partial.split('\n')[1].indexOf('@vi') + 3 },
        } },
        open(invalid, legacy),
        { id: 10, method: 'shutdown' },
        { method: 'exit' },
    ]);
    const results = new Map(replies.filter((r) => r.id !== undefined).map((r) => [r.id, r.result]));
    const labels = (id) => results.get(id).items.map(({ label }) => label);
    for (const trigger of ['.', '(', '>']) {
        assert.ok(results.get(1).capabilities.completionProvider.triggerCharacters.includes(trigger));
    }
    assert.deepEqual(labels(2), ['team']);
    assert.deepEqual(labels(3), ['id']);
    const target = at('team: Team @by', '');
    assert.equal(results.get(4).uri, uri);
    assert.deepEqual(results.get(4).range.start, target);
    assert.equal(results.get(5).length, 2);
    assert.ok(results.get(5).some(({ range }) => range.start.line === target.line));
    assert.match(results.get(6).contents.value, /localField/);
    assert.match(results.get(7).contents.value, /false/);
    const viaItem = (id) => results.get(id).items.find(({ label }) => label === 'via');
    assert.ok(viaItem(8));
    assert.equal(viaItem(8).insertText, undefined);
    assert.equal(viaItem(9).insertTextFormat, 2);
    assert.equal(viaItem(9).insertText, 'via(${1:collection}.${2:member})$0');
    assert.ok(results.get(11).contents.value.includes(key));
    const uniqueItem = (id) => results.get(id).items.find(({ label }) => label === 'unique');
    assert.equal(uniqueItem(12).insertText, undefined);
    assert.equal(uniqueItem(13).insertText, 'unique(fields: [${1:firstField}, ${2:secondField}])$0');
    const lint = (file) => replies.filter((r) => r.method === 'textDocument/publishDiagnostics' && r.params.uri === file)
        .flatMap((r) => r.params.diagnostics);
    assert.deepEqual(lint(uri).filter((d) => d.severity === 1), []);
    const removed = lint(invalid).find((d) => d.code === 'parser.removed_bang_elvis');
    assert.ok(removed);
    assert.equal(legacy.slice(removed.range.start.character, removed.range.end.character), '!:');
});

test('the language server explains storage encryption and preserves in-flight edits', {
    skip: !lspBinary,
    timeout: 15000,
}, async (t) => {
    const root = fs.mkdtempSync(path.join(path.dirname(lspBinary), 'Storage #1-'));
    t.after(() => fs.rmSync(root, { recursive: true, force: true }));
    const uri = pathToFileURL(path.join(root, 'vault.luxo')).href;
    const text = 'model Vault @noTime { id: Int @id note: String @encrypt }\n' +
        'fn probe(): String { return crypto.encrypt() }';
    const changed = 'model Vault @noTime {\n id:Int @id\n // 新字段\n fresh:String? @encrypt\n}';
    const position = (line, prefix) => ({ line, character: text.split('\n')[line].indexOf(prefix) + prefix.length });
    const request = (id, method, extra) => ({
        id, method: 'textDocument/' + method, params: { textDocument: { uri }, ...extra },
    });
    const replies = await exchangeLsp(t, [
        { id: 1, method: 'initialize', params: { capabilities: {} } },
        { method: 'textDocument/didOpen', params: { textDocument: { uri, languageId: 'luxo', version: 1, text } } },
        request(2, 'hover', { position: position(0, '@enc') }),
        request(3, 'completion', { position: position(1, 'crypto.') }),
        { method: 'textDocument/didChange', params: {
            textDocument: { uri, version: 2 }, contentChanges: [{ text: changed }],
        } },
        request(4, 'formatting', { options: { tabSize: 2, insertSpaces: true } }),
        { id: 5, method: 'shutdown' },
        { method: 'exit' },
    ]);
    const result = (id) => replies.find((r) => r.id === id).result;
    const hover = result(2).contents.value;
    for (const word of ['LUXO_FIELD_ENCRYPTION_KEY', 'migrate encrypt', '@hidden']) {
        assert.ok(hover.includes(word), word);
    }
    assert.deepEqual(result(3).items.map((item) => item.label).sort(), ['randomBytes', 'randomHex']);
    const errors = replies.filter((r) => r.method === 'textDocument/publishDiagnostics')
        .flatMap((r) => r.params.diagnostics).filter((item) => item.severity === 1);
    assert.ok(errors.some((issue) => issue.message.includes('crypto.encrypt')));
    const edits = result(4);
    assert.equal(edits.length, 1);
    assert.match(edits[0].newText, /\/\/ 新字段\s+fresh:\s+String\?\s+@encrypt/);
    assert.doesNotMatch(edits[0].newText, /note|probe/);
});
