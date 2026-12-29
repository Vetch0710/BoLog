'use strict';

const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');

const {
  createStorage,
  createInitialState,
  validateState,
  buildBackup,
  parseBackup,
  localDateStr,
  DEFAULT_EXPENSE,
  DEFAULT_INCOME
} = require('../lib/storage');

function tmpDir() {
  return fs.mkdtempSync(path.join(os.tmpdir(), 'bolog-test-'));
}

function daysAgo(n) {
  const d = new Date();
  d.setHours(12, 0, 0, 0);
  d.setDate(d.getDate() - n);
  return localDateStr(d);
}

function addItem(state, over = {}) {
  const ts = Date.now();
  const item = Object.assign(
    { id: crypto.randomUUID(), name: '锻炼', type: 'check', unit: '', active: true, createdAt: ts, updatedAt: ts },
    over
  );
  state.items.push(item);
  return item;
}

function addLog(state, over) {
  state.logs.push(Object.assign({ id: crypto.randomUUID(), note: '', createdAt: Date.now(), updatedAt: Date.now() }, over));
  return state.logs[state.logs.length - 1];
}

function catId(state, kind, name) {
  const c = state.categories.find((x) => x.kind === kind && x.name === name);
  assert.ok(c, `缺少分类 ${kind}/${name}`);
  return c.id;
}

test('首次启动：生成空数据与 16 个内置分类并落盘', () => {
  const dir = tmpDir();
  const st = createStorage(dir);
  const res = st.loadData();
  assert.equal(res.ok, true);
  assert.equal(res.source, 'new');
  assert.equal(res.data.items.length, 0);
  assert.equal(res.data.logs.length, 0);
  assert.equal(res.data.categories.length, DEFAULT_EXPENSE.length + DEFAULT_INCOME.length);
  assert.equal(res.data.categories.filter((c) => c.kind === 'expense' && c.builtin).length, 10);
  assert.equal(res.data.categories.filter((c) => c.kind === 'income' && c.builtin).length, 6);
  assert.ok(fs.existsSync(st.dataFile));
  // 分类 id 是 UUID，不是原型里的 'expense:餐饮'
  for (const c of res.data.categories) {
    assert.match(c.id, /^[0-9a-f-]{36}$/);
  }
});

test('保存与读取：数据完整落盘，第二次保存后生成 .bak', () => {
  const dir = tmpDir();
  const st = createStorage(dir);
  const state = st.loadData().data;

  const item = addItem(state);
  addLog(state, { itemId: item.id, date: daysAgo(0), value: 1 });

  const saved = st.saveData(state);
  assert.equal(saved.ok, true, saved.error);
  // 首次启动落盘的初始空数据会被备份成 .bak（内容为空状态，不含刚才的修改）
  const bakAfterFirst = JSON.parse(fs.readFileSync(st.bakFile, 'utf8'));
  assert.equal(bakAfterFirst.items.length, 0);

  const second = st.saveData(state);
  assert.equal(second.ok, true);
  const bakAfterSecond = JSON.parse(fs.readFileSync(st.bakFile, 'utf8'));
  assert.equal(bakAfterSecond.items.length, 1, '第二次保存时 .bak 应为第一版数据');

  const loaded = createStorage(dir).loadData();
  assert.equal(loaded.ok, true);
  assert.equal(loaded.source, 'main');
  assert.equal(loaded.data.items.length, 1);
  assert.equal(loaded.data.logs.length, 1);
  assert.equal(loaded.data.logs[0].itemId, item.id);
  assert.equal(loaded.data.logs[0].note, '');
});

test('校验：非法数据被拒绝，且原文件不受影响', () => {
  const dir = tmpDir();
  const st = createStorage(dir);
  const state = st.loadData().data;
  const item = addItem(state);
  addLog(state, { itemId: item.id, date: daysAgo(0), value: 1 });
  assert.equal(st.saveData(state).ok, true);
  const before = fs.readFileSync(st.dataFile, 'utf8');

  // 打卡值非法
  state.logs[0].value = 2;
  const bad = st.saveData(state);
  assert.equal(bad.ok, false);
  assert.match(bad.error, /value 必须为 1/);
  assert.equal(fs.readFileSync(st.dataFile, 'utf8'), before);
});

test('校验：每日唯一（打卡 / 记数）、金额与分类、未来日期、名称长度', () => {
  const state = createInitialState();
  const check = addItem(state, { name: '锻炼', type: 'check' });
  const number = addItem(state, { name: '体重', type: 'number', unit: 'kg' });
  const money = addItem(state, { name: '记账', type: 'money' });
  const d = daysAgo(0);

  // 基础合法
  addLog(state, { itemId: check.id, date: d, value: 1 });
  addLog(state, { itemId: number.id, date: d, value: 72.5 });
  addLog(state, {
    itemId: money.id, date: d, kind: 'expense',
    categoryId: catId(state, 'expense', '餐饮'), amount: 28.5
  });
  assert.deepEqual(validateState(state), { ok: true });

  // 打卡同天重复
  const dupCheck = JSON.parse(JSON.stringify(state));
  addLog(dupCheck, { itemId: check.id, date: d, value: 1 });
  assert.match(validateState(dupCheck).error, /多条打卡记录/);

  // 记数同天重复
  const dupNumber = JSON.parse(JSON.stringify(state));
  addLog(dupNumber, { itemId: number.id, date: d, value: 71 });
  assert.match(validateState(dupNumber).error, /多条记数记录/);

  // 记账同天多条合法
  const multiMoney = JSON.parse(JSON.stringify(state));
  addLog(multiMoney, {
    itemId: money.id, date: d, kind: 'expense',
    categoryId: catId(multiMoney, 'expense', '交通'), amount: 4
  });
  assert.deepEqual(validateState(multiMoney), { ok: true });

  // 金额 0 / 负数 / 三位小数
  for (const badAmount of [0, -1, 1.234]) {
    const s = JSON.parse(JSON.stringify(state));
    s.logs[2].amount = badAmount;
    assert.equal(validateState(s).ok, false, `金额 ${badAmount} 应被拒绝`);
  }

  // 分类与收支方向不一致
  const mismatch = JSON.parse(JSON.stringify(state));
  mismatch.logs[2].kind = 'income';
  assert.match(validateState(mismatch).error, /分类与收支方向不一致/);

  // 引用不存在的分类
  const noCat = JSON.parse(JSON.stringify(state));
  noCat.logs[2].categoryId = 'missing';
  assert.match(validateState(noCat).error, /不存在的分类/);

  // 未来日期
  const future = JSON.parse(JSON.stringify(state));
  const tomorrow = daysAgo(-1);
  future.logs[0].date = tomorrow;
  assert.match(validateState(future).error, /晚于今天/);

  // 名称 / 单位 / 备注长度
  const longName = JSON.parse(JSON.stringify(state));
  longName.items[0].name = '一二三四五六七八九十一二三四五六七';
  assert.match(validateState(longName).error, /超过 16 个字/);

  const badUnit = JSON.parse(JSON.stringify(state));
  badUnit.items[0].unit = 'kg';
  assert.match(validateState(badUnit).error, /只有记数事项可以设置单位/);

  const longNote = JSON.parse(JSON.stringify(state));
  longNote.logs[2].note = 'x'.repeat(31);
  assert.match(validateState(longNote).error, /备注超过 30 个字/);
});

test('校验：分类不能全部隐藏，分类名同组内不可重复', () => {
  const state = createInitialState();
  state.categories.filter((c) => c.kind === 'income').forEach((c) => { c.hidden = true; });
  assert.match(validateState(state).error, /收入分类至少要有 1 个未隐藏的/);

  const dup = createInitialState();
  dup.categories.find((c) => c.kind === 'expense' && c.name === '餐饮').name = '其他';
  assert.match(validateState(dup).error, /重复/);
});

test('备份：导出 → 校验 → 预览 → 导入到新目录，数据完全一致', () => {
  const dirA = tmpDir();
  const dirB = tmpDir();
  const stA = createStorage(dirA);
  const state = stA.loadData().data;
  const item = addItem(state, { name: '体重', type: 'number', unit: 'kg' });
  addLog(state, { itemId: item.id, date: daysAgo(1), value: 72.5 });
  const money = addItem(state, { name: '记账', type: 'money' });
  addLog(state, {
    itemId: money.id, date: daysAgo(0), kind: 'expense',
    categoryId: catId(state, 'expense', '餐饮'), amount: 19.9, note: '午饭'
  });
  assert.equal(stA.saveData(state).ok, true);

  const backupPath = path.join(dirA, 'backup.json');
  const exp = stA.exportBackup(state, backupPath);
  assert.equal(exp.ok, true, exp.error);

  const raw = JSON.parse(fs.readFileSync(backupPath, 'utf8'));
  assert.equal(raw.format, 'bolog-backup');
  assert.equal(raw.version, 1);
  assert.ok(raw.exportedAt);
  assert.equal(raw.data.schemaVersion, 1);

  const read = stA.readBackupFile(backupPath);
  assert.equal(read.ok, true, read.error);
  assert.deepEqual(read.preview.items, 2);
  assert.deepEqual(read.preview.logs, 2);
  assert.deepEqual(read.preview.categories, 16);

  const stB = createStorage(dirB);
  stB.loadData();
  const rep = stB.replaceData(read.data);
  assert.equal(rep.ok, true, rep.error);
  assert.deepEqual(rep.data, JSON.parse(JSON.stringify(read.data)));

  const reloaded = createStorage(dirB).loadData();
  assert.equal(reloaded.ok, true);
  assert.equal(reloaded.data.items.length, 2);
  assert.equal(reloaded.data.logs[1].amount, 19.9);
  assert.equal(reloaded.data.logs[1].categoryId, read.data.logs[1].categoryId);
  assert.equal(reloaded.data.categories.length, 16);
});

test('备份解析：坏文件、错格式、错版本、坏数据一律拒绝', () => {
  assert.equal(parseBackup('not json').ok, false);
  assert.match(parseBackup('not json').error, /JSON/);
  assert.match(parseBackup(JSON.stringify({ format: 'other', version: 1, data: {} })).error, /不是 BoLog 备份/);
  assert.match(parseBackup(JSON.stringify({ format: 'bolog-backup', version: 2, data: {} })).error, /版本不受支持/);

  const state = createInitialState();
  const good = buildBackup(state);
  assert.equal(parseBackup(JSON.stringify(good)).ok, true);

  const badItems = JSON.parse(JSON.stringify(good));
  badItems.data.items = 'oops';
  assert.match(parseBackup(JSON.stringify(badItems)).error, /校验失败/);

  const missingField = JSON.parse(JSON.stringify(good));
  delete missingField.data.logs;
  assert.match(parseBackup(JSON.stringify(missingField)).error, /校验失败/);

  // 无 data 外壳
  assert.equal(parseBackup(JSON.stringify({ format: 'bolog-backup', version: 1 })).ok, false);

  // 文件不存在
  const st = createStorage(tmpDir());
  const missing = st.readBackupFile(path.join(tmpDir(), 'nope.json'));
  assert.equal(missing.ok, false);
});

test('恢复：主文件损坏时从 .bak 恢复，坏文件被隔离', () => {
  const dir = tmpDir();
  const st = createStorage(dir);
  const state = st.loadData().data;
  const item = addItem(state, { name: '锻炼', type: 'check' });
  addLog(state, { itemId: item.id, date: daysAgo(0), value: 1 });
  assert.equal(st.saveData(state).ok, true);
  // 再保存一次，让当前版本进入 .bak：先改个名字
  state.items[0].name = '晨练';
  assert.equal(st.saveData(state).ok, true);
  // 此时 data.json = 晨练，.bak = 锻炼
  fs.writeFileSync(st.dataFile, '{ broken json', 'utf8');

  const recovered = createStorage(dir).loadData();
  assert.equal(recovered.ok, true);
  assert.equal(recovered.source, 'backup');
  assert.equal(recovered.recovered, true);
  assert.match(recovered.notice, /已从上次备份恢复/);
  assert.equal(recovered.data.items[0].name, '锻炼');
  // 数据已恢复写回
  const again = createStorage(dir).loadData();
  assert.equal(again.source, 'main');
  assert.equal(again.data.items[0].name, '锻炼');
  // 坏文件被另存
  const quarantined = fs.readdirSync(dir).filter((f) => /^(data\.json|data\.corrupt-\d+\.json)$/.test(f));
  assert.ok(quarantined.some((f) => f !== 'data.json' && f.startsWith('data.corrupt-')));
  // .bak 没被坏文件覆盖
  assert.equal(JSON.parse(fs.readFileSync(st.bakFile, 'utf8')).items[0].name, '锻炼');
});

test('恢复：主文件与备份都不可用 → 隔离坏文件并用空数据重新开始', () => {
  const dir = tmpDir();
  const st = createStorage(dir);
  st.loadData();
  fs.writeFileSync(st.dataFile, 'garbage', 'utf8');
  const res = createStorage(dir).loadData();
  assert.equal(res.ok, true);
  assert.equal(res.source, 'new');
  assert.equal(res.recovered, true);
  assert.match(res.notice, /没有可用备份/);
  assert.equal(res.data.items.length, 0);
  assert.equal(res.data.categories.length, 16);
  assert.ok(fs.readdirSync(dir).some((f) => f.startsWith('data.corrupt-')));
});

test('原子写失败：原 data.json 保持上次内容', () => {
  const dir = tmpDir();
  const st = createStorage(dir);
  const state = st.loadData().data;
  const item = addItem(state, { name: '锻炼', type: 'check' });
  addLog(state, { itemId: item.id, date: daysAgo(0), value: 1 });
  assert.equal(st.saveData(state).ok, true);
  const before = fs.readFileSync(st.dataFile, 'utf8');

  // 让临时文件路径变成一个目录，openSync 会失败
  const tmpPath = st.dataFile + '.tmp';
  fs.mkdirSync(tmpPath);
  state.items[0].name = '不应写入';
  const res = st.saveData(state);
  assert.equal(res.ok, false);
  assert.match(res.error, /写入失败/);
  assert.equal(fs.readFileSync(st.dataFile, 'utf8'), before);
  fs.rmdirSync(tmpPath);

  // 清理后可以正常保存
  assert.equal(st.saveData(state).ok, true);
  assert.equal(createStorage(dir).loadData().data.items[0].name, '不应写入');
});
