'use strict';
'require view';
'require view.airsim.ui as ui';
'require view.airsim.sms as sms';
// 集成版 DJ4G-Agent 没有旧 airsimd 的批量删除接口，所以这一页只做
// 「列表 + 查看全文 + 发送」；批量标记已读/清空属于旧 daemon 的能力。
return view.extend({
	render: function() {
		var parts = sms.render(true);
		return ui.page('messages', '短信，一页管好。', '查看与发送本机 SIM 卡的短信。',
			[parts.inbox, parts.compose]);
	},
	handleSaveApply: null,
	handleSave: null,
	handleReset: null
});
