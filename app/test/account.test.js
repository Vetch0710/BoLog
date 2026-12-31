const test = require('node:test');
const assert = require('node:assert/strict');
const A = require('../src/account.js');

test('用户名规则：3–20 位字母数字下划线，必须包含字母', () => {
  assert.equal(A.usernameError('alice'), '');
  assert.equal(A.usernameError('Alice_01'), '');
  assert.equal(A.usernameError('ab'), '用户名需为 3–20 位字母、数字或下划线');
  assert.equal(A.usernameError('a'.repeat(21)), '用户名需为 3–20 位字母、数字或下划线');
  assert.equal(A.usernameError('12345678'), '用户名需包含至少一个字母，不能全是数字');
  assert.equal(A.usernameError('张三丰'), '用户名只能包含字母、数字和下划线');
  assert.equal(A.usernameError('  '), '请填写用户名');
});

test('邮箱规则：格式校验与归一化', () => {
  assert.equal(A.emailError('a@example.com'), '');
  assert.equal(A.emailError('Alice@Example.COM '), '');
  assert.equal(A.emailError('not-an-email'), '邮箱格式不正确');
  assert.equal(A.emailError(''), '请填写邮箱');
  assert.equal(A.normEmail('  Alice@Example.COM '), 'alice@example.com');
});

test('密码规则：至少 8 位且同时包含字母和数字', () => {
  assert.equal(A.passwordError('Password123'), '');
  assert.equal(A.passwordError('short1'), '密码至少 8 位');
  assert.equal(A.passwordError('abcdefgh'), '密码需同时包含字母和数字');
  assert.equal(A.passwordError('12345678'), '密码需同时包含字母和数字');
  assert.equal(A.passwordError(''), '请填写密码');
  assert.equal(A.passwordError('a1'.repeat(65)), '密码过长（最多 128 个字符）');
});

test('验证码规则：6 位数字', () => {
  assert.equal(A.codeError('123456'), '');
  assert.equal(A.codeError('12 34 56'), '');
  assert.equal(A.codeError('123'), '请输入 6 位数字验证码');
  assert.equal(A.codeError(''), '请输入 6 位验证码');
});

test('同步状态文案：未登录 / 已同步 / 同步中 / 离线 / 登录过期 / 冲突', () => {
  const now = new Date(2026, 11, 31, 12, 0, 0).getTime();
  const at = new Date(2026, 11, 31, 11, 30, 0).getTime();

  let b = A.syncBadge({ loggedIn: false }, now);
  assert.equal(b.key, 'guest');
  assert.equal(b.text, '未登录');

  b = A.syncBadge({ loggedIn: true, status: 'synced', lastSyncAt: at }, now);
  assert.equal(b.key, 'synced');
  assert.equal(b.text, '已同步');
  assert.ok(b.sub.includes('11:30'));

  b = A.syncBadge({ loggedIn: true, status: 'pending', dirty: true }, now);
  assert.equal(b.text, '同步中…');

  b = A.syncBadge({ loggedIn: true, status: 'offline', dirty: true }, now);
  assert.equal(b.text, '离线 · 待同步');
  b = A.syncBadge({ loggedIn: true, status: 'offline', dirty: false }, now);
  assert.equal(b.text, '离线');

  b = A.syncBadge({ loggedIn: true, status: 'needLogin', needLogin: true }, now);
  assert.equal(b.key, 'relogin');

  b = A.syncBadge({ loggedIn: true, status: 'conflict' }, now);
  assert.equal(b.key, 'conflict');
});

test('同步时间：今天 / 昨天 / 更早', () => {
  const now = new Date(2026, 11, 31, 12, 0, 0).getTime();
  assert.equal(A.fmtSyncTime(new Date(2026, 11, 31, 9, 5, 0).getTime(), now), '09:05');
  assert.equal(A.fmtSyncTime(new Date(2026, 11, 30, 23, 59, 0).getTime(), now), '昨天 23:59');
  assert.equal(A.fmtSyncTime(new Date(2026, 11, 20, 8, 0, 0).getTime(), now), '12月20日 08:00');
  assert.equal(A.fmtSyncTime(0, now), '');
});

test('头像占位：首字与稳定配色', () => {
  assert.equal(A.initials('alice'), 'A');
  assert.equal(A.initials(' 阿澈'), '阿');
  assert.equal(A.initials(''), '?');
  const t = A.avatarTone('alice');
  assert.ok(t >= 0 && t < 6);
  assert.equal(t, A.avatarTone('alice'));
});
