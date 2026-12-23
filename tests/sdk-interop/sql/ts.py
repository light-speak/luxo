"""Build both TS module formats and their SQL consumers without downloads."""
import os
from pathlib import Path
import shutil
import subprocess
from evidence import save_evidence, wait_for_projection_gate


def run(args, **kwargs):
    subprocess.run(args, check=True, timeout=120, **kwargs)


def main():
    source = Path(__file__).resolve().parent
    core = source.parents[2]
    evidence = Path(os.environ['LUXO_SQL_SCRATCH']).resolve()
    evidence.relative_to((core / '.tmp').resolve())
    work = evidence / 'ts'
    work.mkdir()
    client = core / 'packages/client'
    plugin = core / 'packages/vite-plugin'
    run(['pnpm', 'build'], cwd=client)
    if os.environ.get('LUXO_SQL_INFERRED') == '1':
        run(['pnpm', 'build'], cwd=plugin)
    else:
        run([str(plugin / 'node_modules/.bin/tsdown'), 'src/codegen.ts', '--no-config',
             '--no-dts', '--format', 'esm', '--deps.never-bundle', '@luxojs/client',
             '--out-dir', str(work / 'generator')], cwd=plugin)
    run(['node', str(source / 'generate.mjs')])
    consumer = 'projection.mjs' if os.environ.get('LUXO_SQL_PROJECTION') == '1' else 'consumer.mjs'
    if os.environ.get('LUXO_SQL_PRECISION') == '1':
        consumer = 'precision.mjs'
    shutil.copy2(source / consumer, work / 'consumer.mjs')
    env = dict(os.environ, NODE_EXTRA_CA_CERTS=os.environ['LUXO_SQL_CERTIFICATE'])
    wait_for_projection_gate()
    for mode in ('cjs', 'esm'):
        # Node normally shares the CJS entry. Exercise the public ESM export as well.
        conditions = ['--conditions=module'] if mode == 'esm' else []
        run(['node', *conditions, str(work / 'consumer.mjs'), mode, os.environ['LUXO_SQL_ENDPOINT']], env=env)
    files = [*work.rglob('*'), *client.glob('src/*.ts'), *plugin.glob('src/*.ts'),
             *plugin.glob('dist/*'), source / 'Inferred.ts', source / 'Relations.ts', source / 'generate.mjs',
             source / 'consumer.mjs']
    save_evidence(files, evidence, 'ts', core.parent)


if __name__ == '__main__':
    main()
