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
			// Reuse the live controls, including the webphone and its event handlers.
			var actions = layout.querySelector('.as-actions');
			var dial = layout.querySelector('.as-dial');
			var status = layout.querySelector('.as-status');
			var gain = pcmGain.render(gainData);
			if (actions && dial && status && actions.parentNode === layout &&
			    dial.parentNode === layout && status.parentNode === layout) {
				layout.classList.add('as-overview-layout');
				actions.className = 'as-col';
				actions.appendChild(dial);
				layout.appendChild(E('div', { 'class': 'as-col' }, [status, gain]));
			} else {
				layout.appendChild(gain);
			}
		}
		return root;
	},
	unload: function () { if (this._panel) this._panel.airsimDispose(); },
	handleSaveApply: null, handleSave: null, handleReset: null
});
