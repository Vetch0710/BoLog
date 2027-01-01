const test = require('node:test');
const assert = require('node:assert/strict');
const R = require('../src/reminders.js');

test('每月几号：按今天或之后找下一个付费日；月末没有该号时夹到月末', () => {
  assert.equal(R.nextMonthlyOnOrAfter(30, '2026-12-30'), '2026-12-30');
  assert.equal(R.nextMonthlyOnOrAfter(30, '2026-12-31'), '2027-01-30');
  assert.equal(R.nextMonthlyOnOrAfter(15, '2026-12-30'), '2027-01-15');
  assert.equal(R.nextMonthlyOnOrAfter(31, '2026-02-01'), '2026-02-28');
  assert.equal(R.nextMonthlyOnOrAfter(31, '2024-02-01'), '2024-02-29');
  assert.equal(R.nextMonthlyOnOrAfter(31, '2026-04-01'), '2026-04-30');
  assert.equal(R.nextBillDate({cycle:'monthly', day:30}, '2026-12-30'), '2026-12-30');
});

test('每年几月几号：当年已过则排到明年；2 月 29 号平年夹到 28 号', () => {
  assert.equal(R.nextYearlyOnOrAfter(3, 15, '2026-12-30'), '2027-03-15');
  assert.equal(R.nextYearlyOnOrAfter(3, 15, '2026-03-15'), '2026-03-15');
  assert.equal(R.nextYearlyOnOrAfter(3, 15, '2026-03-16'), '2027-03-15');
  assert.equal(R.nextYearlyOnOrAfter(2, 29, '2026-01-01'), '2026-02-28');
  assert.equal(R.nextYearlyOnOrAfter(2, 29, '2026-12-30'), '2027-02-28');
  assert.equal(R.nextBillDate({cycle:'yearly', month:12, day:30}, '2026-12-30'), '2026-12-30');
});

test('记录续费后下次付费日顺延：正常 / 提前付未来账期 / 逾期补记', () => {
  const monthly30 = {cycle:'monthly', day:30, nextDate:'2026-12-30'};
  assert.equal(R.nextBillDateAfterPay(monthly30, '2026-12-30'), '2027-01-30');
  const early = {cycle:'monthly', day:30, nextDate:'2027-01-30'};
  assert.equal(R.nextBillDateAfterPay(early, '2026-12-30'), '2027-02-28');
  const overdue = {cycle:'monthly', day:30, nextDate:'2026-11-30'};
  assert.equal(R.nextBillDateAfterPay(overdue, '2026-12-30'), '2027-01-30');
  const yearly = {cycle:'yearly', month:12, day:30, nextDate:'2026-12-30'};
  assert.equal(R.nextBillDateAfterPay(yearly, '2026-12-30'), '2027-12-30');
  const leap = {cycle:'monthly', day:31, nextDate:'2026-02-28'};
  assert.equal(R.nextBillDateAfterPay(leap, '2026-02-28'), '2026-03-31');
});

test('删除续费流水后下次付费日回退：提前付 / 当天付 / 逾期补记 / 跨年周期', () => {
  // 新流水带 recurringDue：直接回退到该笔续费对应的应付日
  const monthly = {id:'b1', cycle:'monthly', day:2, nextDate:'2027-02-02'};
  assert.equal(R.billDueAfterLogRemoved(monthly, {recurringId:'b1', date:'2027-01-01', recurringDue:'2027-01-02'}, '2027-02-02'), '2027-01-02');
  assert.equal(R.billDueAfterLogRemoved(monthly, {recurringId:'b1', date:'2027-01-02', recurringDue:'2027-01-02'}, '2027-02-02'), '2027-01-02');
  // 旧流水无 recurringDue：提前付 / 当天付按付款日期找下一个应付日，逾期补记回推到上一期
  assert.equal(R.billDueAfterLogRemoved(monthly, {recurringId:'b1', date:'2027-01-01'}, '2027-02-02'), '2027-01-02');
  assert.equal(R.billDueAfterLogRemoved(monthly, {recurringId:'b1', date:'2027-01-02'}, '2027-02-02'), '2027-01-02');
  assert.equal(R.billDueAfterLogRemoved(monthly, {recurringId:'b1', date:'2027-01-05'}, '2027-02-02'), '2027-01-02');
  // 每年周期：上一期按年回退
  const yearly = {id:'b2', cycle:'yearly', month:5, day:1, nextDate:'2027-05-01'};
  assert.equal(R.billDueAfterLogRemoved(yearly, {recurringId:'b2', date:'2026-04-28', recurringDue:'2026-05-01'}, '2027-05-01'), '2026-05-01');
  assert.equal(R.billDueAfterLogRemoved(yearly, {recurringId:'b2', date:'2026-05-03'}, '2027-05-01'), '2026-05-01');
  // 小月夹取：3 月 31 号的上一期是 2 月 28 号
  assert.equal(R.billDueAfterLogRemoved({id:'b3', cycle:'monthly', day:31, nextDate:'2027-03-31'}, {recurringId:'b3', date:'2027-03-30', recurringDue:'2027-02-28'}, '2027-03-31'), '2027-02-28');
  // 无需回退：已回到该日 / 账单不存在 / 流水不属于该账单
  assert.equal(R.billDueAfterLogRemoved(monthly, {recurringId:'b1', date:'2027-01-01', recurringDue:'2027-01-02'}, '2027-01-02'), '');
  assert.equal(R.billDueAfterLogRemoved(null, {recurringId:'b1', date:'2027-01-01'}, '2027-02-02'), '');
  assert.equal(R.billDueAfterLogRemoved(monthly, {recurringId:'other', date:'2027-01-01', recurringDue:'2027-01-02'}, '2027-02-02'), '');
  assert.equal(R.billDueAfterLogRemoved(monthly, {date:'2027-01-01'}, '2027-02-02'), '');
});

test('周期文案与折合每月：每月 / 每年，四舍五入只算启用中', () => {
  assert.equal(R.billScheduleLabel({cycle:'monthly', day:5}), '每月 5 号');
  assert.equal(R.billScheduleLabel({cycle:'yearly', month:3, day:15}), '每年 3 月 15 号');
  const list = [
    {amount: 1200, cycle: 'yearly', enabled: true},
    {amount: 100, cycle: 'monthly', enabled: true},
    {amount: 999, cycle: 'monthly', enabled: false}
  ];
  assert.equal(R.monthlyEquivalent(list), 200);
  assert.equal(R.monthlyEquivalent([{amount: 50, cycle: 'monthly', enabled: true}]), 50);
  assert.equal(R.monthlyEquivalent([{amount: 100, cycle: 'yearly', enabled: true}]), 8);
  assert.equal(R.monthlyEquivalent([]), 0);
});

test('时间只到时分：HH:mm 解析与规范化；带秒的不接受', () => {
  assert.deepEqual(R.parseTime('00:00'), {h: 0, mi: 0});
  assert.deepEqual(R.parseTime('09:30'), {h: 9, mi: 30});
  assert.deepEqual(R.parseTime('23:59'), {h: 23, mi: 59});
  assert.equal(R.parseTime('24:00'), null);
  assert.equal(R.parseTime('9:30'), null);
  assert.equal(R.parseTime('09:30:15'), null);
  assert.equal(R.normTime('09:30'), '09:30');
  assert.equal(R.normTime(''), '');
  assert.equal(R.fmtTime('08:05'), '08:05');
});

test('事件提醒精确到时分：提前 N 天从同一时刻开始，到点前不进入提醒期', () => {
  const target = '2027-01-10';
  const start = new Date(2027, 0, 9, 9, 30, 0).getTime();
  assert.equal(R.reminderStartMs(target, 1, '09:30'), start);
  assert.equal(R.isInReminderPeriod(target, 1, '2027-01-09', '09:30', start - 1), false);
  assert.equal(R.isInReminderPeriod(target, 1, '2027-01-09', '09:30', start), true);
  const midnight = new Date(2027, 0, 9, 0, 0, 0).getTime();
  assert.equal(R.reminderStartMs(target, 1, '00:00'), midnight);
  assert.equal(R.isInReminderPeriod(target, 1, '2027-01-09', '00:00', midnight - 1), false);
  assert.equal(R.isInReminderPeriod(target, 1, '2027-01-09', '00:00', midnight), true);
  assert.equal(R.statusOf('2026-12-30', '2026-12-30', '00:00').text, '今天 00:00');
  assert.equal(R.statusOf('2026-12-30', '2026-12-30', '09:30').text, '今天 09:30');
  assert.equal(R.statusOf('2026-12-30', '2026-12-30').text, '今天到期');
  assert.equal(R.statusOf('2027-01-02', '2026-12-30', '09:30').text, '还有 3 天');
});

test('近期提醒：只含事件与每日事项，不含周期账单；角标计数', () => {
  const state = {
    reminders: [
      {id: 'e1', title: '还信用卡', date: '2026-12-30', time: '09:00', done: false},
      {id: 'e2', title: '交水费', date: '2027-01-04', time: '10:00', done: false},
      {id: 'e3', title: '很远的旅行', date: '2027-03-01', time: '00:00', done: false},
      {id: 'e4', title: '已完成', date: '2026-12-30', time: '08:00', done: true}
    ],
    recurring: [
      {id: 'b1', name: '物业费', amount: 1200, categoryId: 'c1', cycle: 'yearly', month: 12, day: 30, nextDate: '2027-01-02', enabled: true},
      {id: 'b2', name: '停用账单', amount: 10, cycle: 'monthly', day: 30, nextDate: '2026-12-30', enabled: false}
    ],
    items: [
      {id: 'i1', name: '称体重', type: 'number', active: true, remindTime: '20:00'},
      {id: 'i2', name: '锻炼', type: 'check', active: true, remindTime: '23:30'},
      {id: 'i3', name: '读书', type: 'check', active: true}
    ],
    logs: [{id: 'l1', itemId: 'i2', date: '2026-12-30', value: 1}]
  };
  const prefs = {billDays: 7, eventDays: 1};
  const list = R.collectNearby(state, prefs, '2026-12-30', 21 * 60);
  // 提醒菜单 / 角标只算事项提醒（事件 + 每日），周期账单 b1 即使在提醒期也不进入
  assert.deepEqual(list.map(x => x.kind + ':' + x.id), ['event:e1', 'daily:i1']);
  assert.equal(list[0].status.text, '今天 09:00');
  assert.equal(R.badgeCount(state, prefs, '2026-12-30', 21 * 60), 2);
  // 周期账单仍会走自己的到期提醒（弹窗 / 系统通知）
  assert.equal(R.collectPopupDue(state, prefs, '2026-12-30', 21 * 60).some(x => x.kind === 'bill'), true);
});

test('提醒总开关：关闭事项提醒后事件与每日不提醒、角标清零；关闭周期账单提醒后账单不弹', () => {
  const state = {
    reminders: [{id: 'e1', title: '还信用卡', date: '2026-12-30', time: '09:00', done: false}],
    recurring: [{id: 'b1', name: '物业费', amount: 1200, cycle: 'monthly', day: 2, nextDate: '2027-01-02', enabled: true}],
    items: [{id: 'i1', name: '称体重', type: 'number', active: true, remindTime: '20:00'}],
    logs: []
  };
  const offItem = {billDays: 7, eventDays: 1, itemRemind: false};
  assert.deepEqual(R.collectNearby(state, offItem, '2026-12-30', 21 * 60), []);
  assert.equal(R.badgeCount(state, offItem, '2026-12-30', 21 * 60), 0);
  assert.deepEqual(R.collectPopupDue(state, offItem, '2026-12-30', 21 * 60).map(x => x.kind + ':' + x.id), ['bill:b1']);

  const offBill = {billDays: 7, eventDays: 1, billRemind: false};
  assert.deepEqual(R.collectPopupDue(state, offBill, '2026-12-30', 21 * 60).map(x => x.kind + ':' + x.id), ['event:e1', 'daily:i1']);
  assert.deepEqual(R.collectNearby(state, offBill, '2026-12-30', 21 * 60).map(x => x.kind + ':' + x.id), ['event:e1', 'daily:i1']);

  const offBoth = {billDays: 7, eventDays: 1, itemRemind: false, billRemind: false};
  assert.deepEqual(R.collectPopupDue(state, offBoth, '2026-12-30', 21 * 60), []);
});

test('气泡去重与文案：当天已弹过的不再收集；周期账单续费后不再提醒', () => {
  const today = '2026-12-30';
  const state = {
    reminders: [
      {id: 'e1', title: '还信用卡', date: today, time: '09:00', done: false},
      {id: 'e2', title: '交水费', date: '2026-12-31', time: '10:00', done: false},
      {id: 'e3', title: '续保', date: today, time: '11:00', done: false, lastNotifiedDate: today}
    ],
    recurring: [{id: 'b1', name: '物业费', amount: 1200, cycle: 'yearly', month: 12, day: 30, nextDate: '2027-01-02', enabled: true}],
    items: [
      {id: 'i1', name: '称体重', type: 'number', active: true, remindTime: '20:00'},
      {id: 'i2', name: '锻炼', type: 'check', active: true, remindTime: '20:00', remindLastDate: today}
    ],
    logs: []
  };
  const due = R.collectPopupDue(state, {billDays: 7, eventDays: 1}, today, 20 * 60);
  assert.deepEqual(due.map(x => x.id), ['e1', 'e2', 'b1', 'i1']);
  const body = R.buildPopupBody(due);
  assert.equal(body, [
    '今天有 4 项待办',
    '· 还信用卡 · 今天 09:00',
    '· 交水费 · 还有 1 天',
    '· 物业费 · 还有 3 天',
    '……还有 1 项'
  ].join('\n'));
  assert.equal(R.buildPopupBody([]), '');

  // 今天续费后 nextDate 顺延到下月，不再进入提醒期
  const paid = JSON.parse(JSON.stringify(state));
  const bill = paid.recurring[0];
  bill.nextDate = R.nextBillDateAfterPay(bill, today);
  assert.equal(bill.nextDate, '2027-12-30');
  assert.equal(R.collectNearby(paid, {billDays: 7, eventDays: 1}, today, 20 * 60).some(x => x.kind === 'bill'), false);
  assert.equal(R.collectPopupDue(paid, {billDays: 7, eventDays: 1}, today, 20 * 60).some(x => x.kind === 'bill'), false);
});

test('带时间的事件提醒在次日：到当天时刻才再弹，不会 0 点提前弹', () => {
  const today = '2027-01-10';
  const state = {
    reminders: [{id: 'e1', title: '开会', date: today, time: '09:00', done: false, lastNotifiedDate: '2027-01-09', remindBeforeDays: 1}],
    recurring: [], items: [], logs: []
  };
  const prefs = {billDays: 7, eventDays: 1};
  const at8 = new Date(2027, 0, 10, 8, 59, 0).getTime();
  const at9 = new Date(2027, 0, 10, 9, 0, 0).getTime();
  assert.deepEqual(R.collectPopupDue(state, prefs, today, 0, at8), []);
  const due = R.collectPopupDue(state, prefs, today, 0, at9);
  assert.equal(due.length, 1);
  assert.equal(due[0].status.text, '今天 09:00');
});

test('每日时间点提醒：到点且当天未记才触发；记账与非每日事项不触发', () => {
  const base = {type: 'number', active: true, remindTime: '22:00'};
  assert.equal(R.isDailyDue(base, false, 21 * 60 + 59), false);
  assert.equal(R.isDailyDue(base, false, 22 * 60), true);
  assert.equal(R.isDailyDue(base, true, 22 * 60 + 30), false);
  assert.equal(R.isDailyDue({...base, remindTime: ''}, false, 23 * 60), false);
  assert.equal(R.isDailyDue({type: 'money', active: true, remindTime: '22:00'}, false, 23 * 60), false);
  assert.equal(R.isDailyDue({...base, active: false}, false, 23 * 60), false);
  assert.equal(R.isDailyDue(base, false, 23 * 60), true);
});
