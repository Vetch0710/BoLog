'use strict';

const test = require('node:test');
const assert = require('node:assert/strict');
const { checkStats, numberStats, moneyStats, spendTrend, addDays } = require('../src/stats');

const T = '2026-12-24';

function checkLogs(dates) {
  return dates.map((date, i) => ({ id: 'l' + i, date, value: 1 }));
}

test('addDays 跨月 / 跨年', () => {
  assert.equal(addDays('2026-12-31', 1), '2027-01-01');
  assert.equal(addDays('2026-03-01', -1), '2026-02-28');
  assert.equal(addDays('2024-03-01', -1), '2024-02-29');
});

test('打卡：打卡天数只算区间内，当前连续今天没打则从昨天数', () => {
  const logs = checkLogs(['2026-12-24', '2026-12-23', '2026-12-22', '2026-12-20', '2026-12-19', '2026-12-18', '2026-12-17']);
  const st = checkStats(logs, T, '2026-12-01', T);
  assert.equal(st.count, 7);
  assert.equal(st.current, 3); // 24,23,22
  assert.equal(st.longest, 4); // 20,19,18,17

  // 今天还没打卡，昨天打了 → 连续算到昨天
  const noToday = checkStats(checkLogs(['2026-12-23', '2026-12-22', '2026-12-21']), T, '2026-12-01', T);
  assert.equal(noToday.current, 3);
  assert.equal(noToday.count, 3);

  // 今天和昨天都没打 → 当前连续为 0
  const broken = checkStats(checkLogs(['2026-12-22', '2026-12-21']), T, '2026-12-01', T);
  assert.equal(broken.current, 0);
});

test('打卡：最长连续是全部历史，不受所选区间限制；区间只影响天数与日历', () => {
  const logs = checkLogs([
    '2026-11-01', '2026-11-02', '2026-11-03', '2026-11-04', '2026-11-05', // 5 连
    '2026-12-23', '2026-12-24' // 区间内 2 天
  ]);
  const st = checkStats(logs, T, '2026-12-01', T);
  assert.equal(st.count, 2);
  assert.equal(st.longest, 5);
  assert.equal(st.current, 2);
  assert.deepEqual(st.dates, ['2026-12-23', '2026-12-24']);
});

test('打卡：空数据与重复日期', () => {
  const empty = checkStats([], T, '2026-12-01', T);
  assert.deepEqual({ count: empty.count, current: empty.current, longest: empty.longest }, { count: 0, current: 0, longest: 0 });

  // 即便异常数据里有重名日期，也按一天算
  const dup = checkStats(checkLogs(['2026-12-24', '2026-12-24']), T, '2026-12-01', T);
  assert.equal(dup.count, 1);
  assert.equal(dup.current, 1);
});

test('记数：区间首末变化、最高最低平均、最新一次取全部历史', () => {
  const mk = (date, value, updatedAt = 1) => ({ id: date, date, value, updatedAt });
  const logs = [
    mk('2026-12-01', 70),
    mk('2026-12-10', 73),
    mk('2026-12-20', 68),
    mk('2026-12-30', 71) // 在区间外（若区间止于 24 日），但属于全部历史
  ];
  const st = numberStats(logs, '2026-12-01', '2026-12-24');
  assert.equal(st.count, 3);
  assert.equal(st.change, -2); // 68 - 70
  assert.equal(st.max, 73);
  assert.equal(st.maxDate, '2026-12-10');
  assert.equal(st.min, 68);
  assert.equal(st.minDate, '2026-12-20');
  assert.equal(st.avg, (70 + 73 + 68) / 3);
  assert.equal(st.latest.date, '2026-12-30');
  assert.equal(st.latest.value, 71);
  assert.deepEqual(st.points.map((p) => p.date), ['2026-12-01', '2026-12-10', '2026-12-20']);
});

test('记数：只有一条时变化为 null；空区间保留 latest', () => {
  const one = numberStats([{ id: 'a', date: '2026-12-24', value: 72.5, updatedAt: 1 }], '2026-12-01', '2026-12-24');
  assert.equal(one.count, 1);
  assert.equal(one.change, null);
  assert.equal(one.max, 72.5);
  assert.equal(one.min, 72.5);

  const none = numberStats([{ id: 'a', date: '2026-11-01', value: 72.5, updatedAt: 1 }], '2026-12-01', '2026-12-24');
  assert.equal(none.count, 0);
  assert.equal(none.change, null);
  assert.equal(none.latest.date, '2026-11-01');
});

test('记数：同日多条按 updatedAt 取最新（防御性）', () => {
  const st = numberStats(
    [
      { id: 'a', date: '2026-12-24', value: 72.0, updatedAt: 100 },
      { id: 'b', date: '2026-12-24', value: 72.5, updatedAt: 200 }
    ],
    '2026-12-01',
    '2026-12-24'
  );
  assert.equal(st.last.value, 72.5);
  assert.equal(st.change, 0.5);
});

test('记账：按分累加，无浮点误差；收支分组合计与结余', () => {
  const logs = [
    { date: '2026-12-10', kind: 'expense', categoryId: 'c1', amount: 0.1 },
    { date: '2026-12-10', kind: 'expense', categoryId: 'c2', amount: 0.2 },
    { date: '2026-12-11', kind: 'expense', categoryId: 'c1', amount: 19.99 },
    { date: '2026-12-12', kind: 'income', categoryId: 'c9', amount: 6200 },
    { date: '2026-12-12', kind: 'income', categoryId: 'c9', amount: 0.01 }
  ];
  const st = moneyStats(logs, '2026-12-01', '2026-12-24');
  assert.equal(st.expenseC, 2029); // 0.1 + 0.2 + 19.99 = 20.29
  assert.equal(st.incomeC, 620001);
  assert.equal(st.balanceC, 620001 - 2029);
  assert.equal(st.expenseC / 100, 20.29);

  assert.deepEqual(st.rows.expense, [
    { categoryId: 'c1', cents: 2009, pct: 2009 / 2029 },
    { categoryId: 'c2', cents: 20, pct: 20 / 2029 }
  ]);
  assert.equal(st.rows.income.length, 1);
  assert.equal(st.rows.income[0].cents, 620001);
  assert.equal(st.rows.income[0].pct, 1);
});

test('记账：区间过滤、空数据', () => {
  const logs = [
    { date: '2026-11-30', kind: 'expense', categoryId: 'c1', amount: 100 },
    { date: '2026-12-01', kind: 'expense', categoryId: 'c1', amount: 10 },
    { date: '2026-12-24', kind: 'income', categoryId: 'c9', amount: 5 }
  ];
  // moneyStats 调用方会先按 item 过滤；区间过滤在其内部完成
  const inRange = moneyStats(logs.filter((l) => l.date >= '2026-12-01' && l.date <= '2026-12-24'), '2026-12-01', '2026-12-24');
  assert.equal(inRange.count, 2);
  assert.equal(inRange.expenseC, 1000);
  assert.equal(inRange.incomeC, 500);
  assert.equal(inRange.balanceC, -500);

  const empty = moneyStats([], '2026-12-01', '2026-12-24');
  assert.equal(empty.count, 0);
  assert.equal(empty.expenseC, 0);
  assert.deepEqual(empty.rows.expense, []);
});


test('支出趋势：按日补齐无支出日期、只算支出、排除区间外与收入', () => {
  const logs = [
    { date: '2026-12-10', kind: 'expense', amount: 0.1 },
    { date: '2026-12-10', kind: 'expense', amount: 0.2 },
    { date: '2026-12-12', kind: 'expense', amount: 19.99 },
    { date: '2026-12-12', kind: 'income', amount: 6200 },
    { date: '2026-12-09', kind: 'expense', amount: 99 },
    { date: '2026-12-13', kind: 'expense', amount: 8 }
  ];
  const tr = spendTrend(logs, '2026-12-10', '2026-12-12', 'day');
  assert.equal(tr.grain, 'day');
  assert.deepEqual(tr.points.map((p) => p.key), ['2026-12-10', '2026-12-11', '2026-12-12']);
  assert.deepEqual(tr.points.map((p) => p.cents), [30, 0, 1999]);
  assert.deepEqual(tr.points.map((p) => p.label), ['12/10', '12/11', '12/12']);
  assert.equal(tr.totalCents, 2029);
});

test('支出趋势：按月跨年分组；同月多笔累加；空月为 0', () => {
  const logs = [
    { date: '2025-12-31', kind: 'expense', amount: 10 },
    { date: '2026-01-02', kind: 'expense', amount: 20.5 },
    { date: '2026-01-20', kind: 'expense', amount: 4.5 },
    { date: '2026-03-01', kind: 'expense', amount: 7 },
    { date: '2026-03-01', kind: 'income', amount: 100 }
  ];
  const tr = spendTrend(logs, '2025-12-01', '2026-03-31', 'month');
  assert.equal(tr.grain, 'month');
  assert.deepEqual(tr.points.map((p) => p.key), ['2025-12', '2026-01', '2026-02', '2026-03']);
  assert.deepEqual(tr.points.map((p) => p.cents), [1000, 2500, 0, 700]);
  assert.equal(tr.points[0].label, '25/12');
  assert.equal(tr.points[1].label, '26/01');
  assert.equal(tr.totalCents, 4200);
});

test('支出趋势：单月同年标签用「N月」；空数据总支出 0', () => {
  const tr = spendTrend([], '2026-12-01', '2026-12-31', 'month');
  assert.deepEqual(tr.points.map((p) => p.label), ['12月']);
  assert.equal(tr.totalCents, 0);
  assert.ok(tr.points.every((p) => p.cents === 0));
});

test('支出趋势：单日区间只有一个点', () => {
  const tr = spendTrend([{ date: '2026-12-25', kind: 'expense', amount: 12.34 }], '2026-12-25', '2026-12-25', 'day');
  assert.equal(tr.points.length, 1);
  assert.equal(tr.points[0].cents, 1234);
  assert.equal(tr.totalCents, 1234);
});
