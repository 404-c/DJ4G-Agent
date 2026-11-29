'use strict';
'require view';
'require view.airsim.ui as ui';
'require view.airsim.manage as manage';

// 维护页在集成版里只保留真实可用的部分：脱敏诊断导出 + 版本信息 + 系统信息。
// 备份/恢复/流卸载/内核升级都依赖已退役的旧 daemon，不在本页暴露。
return view.extend({
	load: function() { return manage.load(); },
	render: function(data) {
		var m = manage.render(data, 'maintenance');
		var s = (data && data[1]) || {};
		var info = ui.card('系统信息', [
			E('div', { 'class': 'as-row' }, [E('dt', {}, '产品'), E('dd', {}, String(s.product || 'AirSIM for DJ4G'))]),
			E('div', { 'class': 'as-row' }, [E('dt', {}, '模式'), E('dd', {}, String(s.mode || '未知'))]),
			E('div', { 'class': 'as-row' }, [E('dt', {}, '端口'), E('dd', {}, '配对 ' + (s.pairing_port || '-') + ' / 控制 ' + (s.control_port || '-') + ' / PCM ' + (s.pcm_port || '-'))]),
			E('div', { 'class': 'as-row' }, [E('dt', {}, '局域网地址'), E('dd', {}, String(s.lan_ip || '-'))]),
			E('p', { 'class': 'as-caption' }, '升级与内核切换请走刷机或手工替换流程；本页只读展示与导出。')
		]);
		return ui.page('maintenance', '诊断与版本。', '导出脱敏诊断、查看当前版本与运行信息。', [
			m.diagnostics, m.update, info
		]);
	},
	handleSaveApply: null, handleSave: null, handleReset: null
});
