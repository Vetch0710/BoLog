'use strict';

/**
 * BoLog 本地存储层
 * - 数据文件：<dataDir>/data.json（format: bolog-data, schemaVersion: 1）
 * - 上一版备份：<dataDir>/data.bak.json
 * - 写入：先写 .tmp → fsync → 备份当前有效文件到 .bak → rename 原子替换
 * - 备份导出 / 导入校验：format bolog-backup, version 1
 */

const fs = require('node:fs');
const path = require('node:path');
const { randomUUID } = require('node:crypto');

const DATA_FORMAT = 'bolog-data';
const SCHEMA_VERSION = 1;
const BACKUP_FORMAT = 'bolog-backup';
const BACKUP_VERSION = 1;
const MAX_BACKUP_BYTES = 20 * 1024 * 1024;

const DEFAULT_EXPENSE = ['餐饮', '交通', '购物', '日用', '娱乐', '医疗', '居住', '学习', '人情', '其他'];
const DEFAULT_INCOME = ['工资', '奖金', '兼职', '理财', '红包', '其他'];

const ITEM_TYPES = ['check', 'number', 'money'];
const KINDS = ['expense', 'income'];

function pad2(n) {
  return String(n).padStart(2, '0');
}

/** 本地日历日 YYYY-MM-DD（不用 UTC，避免时区偏移） */
function localDateStr(d = new Date()) {
  return `${d.getFullYear()}-${pad2(d.getMonth() + 1)}-${pad2(d.getDate())}`;
}

function isValidDateStr(s) {
  if (typeof s !== 'string' || !/^\d{4}-\d{2}-\d{2}$/.test(s)) return false;
  const [y, m, d] = s.split('-').map(Number);
  const dt = new Date(y, m - 1, d);
  return dt.getFullYear() === y && dt.getMonth() === m - 1 && dt.getDate() === d;
}

function isPlainObject(v) {
  return v !== null && typeof v === 'object' && !Array.isArray(v);
}

/** 按字符数计长度（中文、emoji 都按 1 个字） */
function charLen(s) {
  return Array.from(s).length;
}

function isFiniteNumber(v) {
  return typeof v === 'number' && Number.isFinite(v);
}

function isTimestamp(v) {
  return isFiniteNumber(v) && v >= 0;
}

/** 生成默认分类集合（内置支出 10 + 收入 6） */
function createDefaultCategories(now = Date.now()) {
  const out = [];
  DEFAULT_EXPENSE.forEach((name, i) => {
    out.push({ id: randomUUID(), name, kind: 'expense', hidden: false, builtin: true, createdAt: now + i });
  });
  DEFAULT_INCOME.forEach((name, i) => {
    out.push({ id: randomUUID(), name, kind: 'income', hidden: false, builtin: true, createdAt: now + 100 + i });
  });
  return out;
}

function createInitialState(now = Date.now()) {
  return { schemaVersion: SCHEMA_VERSION, items: [], categories: createDefaultCategories(now), logs: [] };
}

/**
 * 校验一份数据结构（磁盘 data.json 或备份 data 部分）。
 * 成功返回 { ok: true }；失败返回 { ok: false, error: '…' }。
 */
function validateState(data, opts = {}) {
  const today = opts.today || localDateStr();
  const errors = [];
  const err = (m) => { if (errors.length < 20) errors.push(m); };

  if (!isPlainObject(data)) return { ok: false, error: '数据不是对象' };
  if (data.schemaVersion !== SCHEMA_VERSION) {
    err(`schemaVersion 不受支持（需要 ${SCHEMA_VERSION}）`);
  }
  const { items, categories, logs } = data;
  if (!Array.isArray(items)) err('items 必须是数组');
  if (!Array.isArray(categories)) err('categories 必须是数组');
  if (!Array.isArray(logs)) err('logs 必须是数组');
  if (errors.length) return { ok: false, error: errors.join('；') };

  /* ---- categories ---- */
  if (categories.length > 1000) err('分类数量超出上限（1000）');
  const catById = new Map();
  const catNameKey = new Set();
  categories.forEach((c, i) => {
    const at = `分类[${i}]`;
    if (!isPlainObject(c)) { err(`${at}格式错误`); return; }
    if (typeof c.id !== 'string' || c.id === '') err(`${at}缺少 id`);
    else if (catById.has(c.id)) err(`${at}的 id 重复`);
    else catById.set(c.id, c);
    if (typeof c.name !== 'string') err(`${at}缺少名称`);
    else {
      const n = c.name.trim();
      if (!n) err(`${at}名称为空`);
      else if (charLen(n) > 6) err(`${at}「${n}」名称超过 6 个字`);
      if (n !== c.name) err(`${at}名称含首尾空格`);
    }
    if (!KINDS.includes(c.kind)) err(`${at}的 kind 无效`);
    if (typeof c.hidden !== 'boolean') err(`${at}的 hidden 必须是布尔值`);
    if (typeof c.builtin !== 'boolean') err(`${at}的 builtin 必须是布尔值`);
    if (!isTimestamp(c.createdAt)) err(`${at}的 createdAt 无效`);
    if (typeof c.kind === 'string' && typeof c.name === 'string') {
      const key = `${c.kind}|${c.name}`;
      if (catNameKey.has(key)) err(`分类「${c.name}」在${c.kind === 'expense' ? '支出' : '收入'}里重复`);
      catNameKey.add(key);
    }
  });
  KINDS.forEach((kind) => {
    const hasVisible = categories.some((c) => isPlainObject(c) && c.kind === kind && c.hidden === false);
    if (!hasVisible) err(`${kind === 'expense' ? '支出' : '收入'}分类至少要有 1 个未隐藏的`);
  });

  /* ---- items ---- */
  if (items.length > 1000) err('事项数量超出上限（1000）');
  const itemById = new Map();
  items.forEach((it, i) => {
    const at = `事项[${i}]`;
    if (!isPlainObject(it)) { err(`${at}格式错误`); return; }
    if (typeof it.id !== 'string' || it.id === '') err(`${at}缺少 id`);
    else if (itemById.has(it.id)) err(`${at}的 id 重复`);
    else itemById.set(it.id, it);
    if (typeof it.name !== 'string') err(`${at}缺少名称`);
    else {
      const n = it.name.trim();
      if (!n) err(`${at}名称为空`);
      else if (charLen(n) > 16) err(`${at}「${n}」名称超过 16 个字`);
      if (n !== it.name) err(`${at}名称含首尾空格`);
    }
    if (!ITEM_TYPES.includes(it.type)) err(`${at}的 type 无效`);
    if (typeof it.unit !== 'string') err(`${at}的 unit 必须是文本`);
    else {
      if (charLen(it.unit) > 4) err(`${at}的单位超过 4 个字`);
      if (it.type !== 'number' && it.unit !== '') err(`${at}只有记数事项可以设置单位`);
    }
    if (typeof it.active !== 'boolean') err(`${at}的 active 必须是布尔值`);
    if (!isTimestamp(it.createdAt)) err(`${at}的 createdAt 无效`);
    if (!isTimestamp(it.updatedAt)) err(`${at}的 updatedAt 无效`);
  });

  /* ---- logs ---- */
  if (logs.length > 300000) err('记录数量超出上限（300000）');
  const logIds = new Set();
  const dailyKey = new Set();
  logs.forEach((l, i) => {
    const at = `记录[${i}]`;
    if (!isPlainObject(l)) { err(`${at}格式错误`); return; }
    if (typeof l.id !== 'string' || l.id === '') err(`${at}缺少 id`);
    else if (logIds.has(l.id)) err(`${at}的 id 重复`);
    else logIds.add(l.id);

    const it = itemById.get(l.itemId);
    if (!it) err(`${at}引用了不存在的事项`);
    if (!isValidDateStr(l.date)) err(`${at}日期无效（需 YYYY-MM-DD）`);
    else if (l.date > today) err(`${at}日期 ${l.date} 晚于今天`);
    if (!isTimestamp(l.createdAt)) err(`${at}的 createdAt 无效`);
    if (!isTimestamp(l.updatedAt)) err(`${at}的 updatedAt 无效`);
    if (typeof l.note !== 'string') err(`${at}的 note 必须是文本`);
    else if (charLen(l.note) > 30) err(`${at}的备注超过 30 个字`);

    if (!it) return;

    if (it.type === 'check') {
      if (l.value !== 1) err(`${at}打卡记录的 value 必须为 1`);
      if (l.kind !== undefined || l.categoryId !== undefined || l.amount !== undefined) err(`${at}打卡记录不应包含金额字段`);
      if (l.itemId && l.date) {
        const key = `${l.itemId}|${l.date}`;
        if (dailyKey.has(key)) err(`事项「${it.name}」在 ${l.date} 有多条打卡记录`);
        dailyKey.add(key);
      }
    } else if (it.type === 'number') {
      if (!isFiniteNumber(l.value)) err(`${at}记数记录的 value 必须是数字`);
      else if (Math.abs(l.value) > 1e12) err(`${at}数值超出范围`);
      if (l.kind !== undefined || l.categoryId !== undefined || l.amount !== undefined) err(`${at}记数记录不应包含金额字段`);
      if (l.itemId && l.date) {
        const key = `${l.itemId}|${l.date}`;
        if (dailyKey.has(key)) err(`事项「${it.name}」在 ${l.date} 有多条记数记录`);
        dailyKey.add(key);
      }
    } else if (it.type === 'money') {
      if (!KINDS.includes(l.kind)) err(`${at}的收支类型无效`);
      if (!isFiniteNumber(l.amount) || l.amount <= 0) err(`${at}金额必须大于 0`);
      else {
        if (l.amount > 1e9) err(`${at}金额超出范围`);
        if (Math.abs(l.amount * 100 - Math.round(l.amount * 100)) > 1e-6) err(`${at}金额最多两位小数`);
      }
      const c = catById.get(l.categoryId);
      if (!c) err(`${at}引用了不存在的分类`);
      else if (c.kind !== l.kind) err(`${at}的分类与收支方向不一致`);
      if (l.value !== undefined) err(`${at}记账记录不应包含 value`);
    }
  });

  if (errors.length) return { ok: false, error: errors.join('；') };
  return { ok: true };
}

function pickState(data) {
  return {
    schemaVersion: SCHEMA_VERSION,
    items: data.items,
    categories: data.categories,
    logs: data.logs
  };
}

function buildBackup(state, now = new Date()) {
  return {
    format: BACKUP_FORMAT,
    version: BACKUP_VERSION,
    exportedAt: now.toISOString(),
    data: pickState(state)
  };
}

/** 解析并校验备份文本 */
function parseBackup(text, opts = {}) {
  if (typeof text !== 'string') return { ok: false, error: '备份文件内容无效' };
  let obj;
  try { obj = JSON.parse(text); } catch (e) { return { ok: false, error: '不是有效的 JSON 文件' }; }
  if (!isPlainObject(obj) || obj.format !== BACKUP_FORMAT) return { ok: false, error: '不是 BoLog 备份文件' };
  if (obj.version !== BACKUP_VERSION) return { ok: false, error: `备份版本不受支持（需要 v${BACKUP_VERSION}）` };
  if (!isPlainObject(obj.data)) return { ok: false, error: '备份缺少 data 字段' };
  const v = validateState(obj.data, opts);
  if (!v.ok) return { ok: false, error: `备份数据校验失败：${v.error}` };
  return {
    ok: true,
    data: pickState(obj.data),
    exportedAt: typeof obj.exportedAt === 'string' ? obj.exportedAt : ''
  };
}

/**
 * @param {string} dataDir 数据目录（例如 %APPDATA%\\BoLog）
 */
function createStorage(dataDir) {
  const dataFile = path.join(dataDir, 'data.json');
  const bakFile = path.join(dataDir, 'data.bak.json');
  const tmpFile = path.join(dataDir, 'data.json.tmp');

  function ensureDir() {
    fs.mkdirSync(dataDir, { recursive: true });
  }

  function quarantine(raw) {
    try {
      const name = `data.corrupt-${Date.now()}.json`;
      fs.writeFileSync(path.join(dataDir, name), raw, 'utf8');
      return name;
    } catch (e) {
      return null;
    }
  }

  function readStateFile(file) {
    if (!fs.existsSync(file)) return { missing: true };
    let raw;
    try {
      raw = fs.readFileSync(file, 'utf8');
    } catch (e) {
      return { ioError: String((e && e.message) || e) };
    }
    let obj;
    try {
      obj = JSON.parse(raw);
    } catch (e) {
      return { corrupt: true, raw, error: 'JSON 解析失败' };
    }
    if (!isPlainObject(obj) || obj.format !== DATA_FORMAT) {
      return { corrupt: true, raw, error: '文件格式标识不正确' };
    }
    const src = { schemaVersion: obj.schemaVersion, items: obj.items, categories: obj.categories, logs: obj.logs };
    const v = validateState(src);
    if (!v.ok) return { corrupt: true, raw, error: v.error };
    return { state: src };
  }

  function writeInternal(state) {
    ensureDir();
    // 只备份"当前能通过校验"的 data.json，避免把损坏文件覆盖到完好的 .bak 上
    const cur = readStateFile(dataFile);
    if (cur.state) {
      try { fs.copyFileSync(dataFile, bakFile); } catch (e) { /* 备份失败不阻塞主写入 */ }
    }
    const doc = {
      format: DATA_FORMAT,
      schemaVersion: SCHEMA_VERSION,
      items: state.items,
      categories: state.categories,
      logs: state.logs
    };
    const text = JSON.stringify(doc, null, 2);
    let fd;
    try {
      fd = fs.openSync(tmpFile, 'w');
      fs.writeFileSync(fd, text, 'utf8');
      fs.fsyncSync(fd);
      fs.closeSync(fd);
      fd = undefined;
      fs.renameSync(tmpFile, dataFile);
    } catch (e) {
      if (fd !== undefined) {
        try { fs.closeSync(fd); } catch (e2) { /* ignore */ }
      }
      try { if (fs.existsSync(tmpFile) && fs.statSync(tmpFile).isFile()) fs.unlinkSync(tmpFile); } catch (e2) { /* ignore */ }
      throw e;
    }
  }

  function loadData() {
    try {
      ensureDir();
      const main = readStateFile(dataFile);

      if (main.state) return { ok: true, data: main.state, source: 'main' };

      if (main.ioError) {
        return { ok: false, error: `读取数据文件失败：${main.ioError}` };
      }

      // 主文件缺失或损坏 → 尝试 .bak
      const bak = readStateFile(bakFile);
      if (bak.state) {
        const brokenName = main.corrupt ? quarantine(main.raw) : null;
        try { writeInternal(bak.state); } catch (e) { /* 恢复写回失败不阻塞本次使用 */ }
        return {
          ok: true,
          data: bak.state,
          source: 'backup',
          recovered: true,
          notice: main.corrupt
            ? `主数据文件损坏，已从上次备份恢复${brokenName ? `（损坏文件另存为 ${brokenName}）` : ''}`
            : '主数据文件丢失，已从上次备份恢复'
        };
      }

      // 两手都空（首次使用）或都坏
      if (main.corrupt) {
        const brokenName = quarantine(main.raw);
        const fresh = createInitialState();
        writeInternal(fresh);
        return {
          ok: true,
          data: fresh,
          source: 'new',
          recovered: true,
          notice: `主数据文件损坏且没有可用备份，已重新开始${brokenName ? `（损坏文件另存为 ${brokenName}）` : ''}`
        };
      }

      const fresh = createInitialState();
      writeInternal(fresh);
      return { ok: true, data: fresh, source: 'new' };
    } catch (e) {
      return { ok: false, error: String((e && e.message) || e) };
    }
  }

  function saveData(state) {
    const v = validateState(state);
    if (!v.ok) return { ok: false, error: `数据校验失败：${v.error}` };
    try {
      writeInternal(pickState(state));
      return { ok: true, savedAt: Date.now() };
    } catch (e) {
      return { ok: false, error: `写入失败：${String((e && e.message) || e)}` };
    }
  }

  function replaceData(data) {
    const v = validateState(data);
    if (!v.ok) return { ok: false, error: `数据校验失败：${v.error}` };
    const normalized = pickState(data);
    try {
      writeInternal(normalized);
      return { ok: true, data: normalized };
    } catch (e) {
      return { ok: false, error: `写入失败：${String((e && e.message) || e)}` };
    }
  }

  function exportBackup(state, filePath) {
    const v = validateState(state);
    if (!v.ok) return { ok: false, error: `当前数据未通过校验：${v.error}` };
    try {
      const doc = buildBackup(pickState(state));
      fs.writeFileSync(filePath, JSON.stringify(doc, null, 2), 'utf8');
      return { ok: true, path: filePath };
    } catch (e) {
      return { ok: false, error: `写入备份失败：${String((e && e.message) || e)}` };
    }
  }

  function readBackupFile(filePath) {
    try {
      const stat = fs.statSync(filePath);
      if (!stat.isFile()) return { ok: false, error: '选择的不是文件' };
      if (stat.size > MAX_BACKUP_BYTES) return { ok: false, error: '备份文件超过 20 MB，无法导入' };
      const text = fs.readFileSync(filePath, 'utf8');
      const parsed = parseBackup(text);
      if (!parsed.ok) return parsed;
      const d = parsed.data;
      return {
        ok: true,
        data: d,
        preview: {
          items: d.items.length,
          logs: d.logs.length,
          categories: d.categories.length,
          exportedAt: parsed.exportedAt
        }
      };
    } catch (e) {
      return { ok: false, error: `读取备份文件失败：${String((e && e.message) || e)}` };
    }
  }

  return {
    dataDir,
    dataFile,
    bakFile,
    loadData,
    saveData,
    replaceData,
    exportBackup,
    readBackupFile
  };
}

module.exports = {
  DATA_FORMAT,
  SCHEMA_VERSION,
  BACKUP_FORMAT,
  BACKUP_VERSION,
  MAX_BACKUP_BYTES,
  DEFAULT_EXPENSE,
  DEFAULT_INCOME,
  localDateStr,
  isValidDateStr,
  createInitialState,
  validateState,
  buildBackup,
  parseBackup,
  createStorage
};
