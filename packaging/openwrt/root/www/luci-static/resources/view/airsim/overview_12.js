'use strict';
'require view';
'require view.airsim.pcm_gain as pcmGain';
'require view.airsim.overview_panel_4 as panel';
'require view.airsim.webphone as webphone';

return view.extend({
	load: function () { return Promise.all([panel.load(), pcmGain.load().catch(function () { return null; })]); },
	render: function (loaded) {
		var data = loaded && loaded[0], gainData = loaded && loaded[1];
		var root = this._panel = panel.render(data, false, webphone);
		var layout = root.querySelector('.as-layout');
		if (layout) {
			layout.appendChild(pcmGain.render(gainData));
			var title = function (s) { return String(((s.querySelector('h3') || {}).textContent || '')).trim(); };
			var rightTitles = ['设备状态', '通话声音', '通话音量'];
			var leftCol = E('div', { 'class': 'as-col' }), rightCol = E('div', { 'class': 'as-col' });
			Array.prototype.slice.call(layout.querySelectorAll('section')).forEach(function (sec) {
				(sec.style.width = '100%');
				(sec.style.boxSizing = 'border-box');
				if (rightTitles.indexOf(title(sec)) >= 0) rightCol.appendChild(sec); else leftCol.appendChild(sec);
			});
			layout.style.display = 'flex';
			layout.style.gap = '16px';
			layout.style.alignItems = 'flex-start';
			[leftCol, rightCol].forEach(function (col) {
				col.style.flex = '0 0 calc(50% - 8px)';
				col.style.width = 'calc(50% - 8px)';
				col.style.display = 'flex';
				col.style.flexDirection = 'column';
				col.style.gap = '16px';
				col.style.minWidth = '0';
				Array.prototype.forEach.call(col.children, function (sec, i) { sec.style.order = String(i + 1); });
			});
			layout.replaceChildren(leftCol, rightCol);
		}
		return root;
	},
	unload: function () { if (this._panel) this._panel.airsimDispose(); },
	handleSaveApply: null, handleSave: null, handleReset: null
});
