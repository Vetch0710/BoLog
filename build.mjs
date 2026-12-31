// 构建 BoLog 手机网页版（临时版）静态产物：src/ → dist/
// 用法：node build.mjs        （生产产物，CSP 只放行线上 API）
//       node build.mjs --dev  （额外生成 dist-dev/，CSP 放行本机 mock 服务端，仅本地联调用）
import { cpSync, existsSync, mkdirSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { dirname, join } from 'node:path';
import { fileURLToPath } from 'node:url';

const root = dirname(fileURLToPath(import.meta.url));
const src = join(root, 'src');
const dev = process.argv.includes('--dev');

const FILES = [
  'index.html', 'app.js', 'styles.css', 'mobile.css', 'fonts.css',
  'stats.js', 'reminders.js', 'account.js', 'web-bridge.js', 'lockzoom.js', 'sfx.js', 'push.js',
  'logo.png', 'apple-touch-icon.png', 'icon-192.png', 'icon-512.png',
  'manifest.webmanifest', 'sw.js', 'fonts'
];

function build(outDir, devMode) {
  if (existsSync(outDir)) rmSync(outDir, { recursive: true, force: true });
  mkdirSync(outDir, { recursive: true });
  for (const f of FILES) {
    const from = join(src, f);
    if (!existsSync(from)) { console.warn('missing:', f); continue; }
    cpSync(from, join(outDir, f), { recursive: true });
  }
  if (devMode) {
    const p = join(outDir, 'index.html');
    let html = readFileSync(p, 'utf8');
    html = html.replace("connect-src 'self' https://api.bobobo.cyou", "connect-src 'self' https://api.bobobo.cyou http://127.0.0.1:* http://localhost:*");
    writeFileSync(p, html);
  }
  console.log('built', outDir);
}

build(join(root, 'dist'), false);
if (dev) build(join(root, 'dist-dev'), true);
