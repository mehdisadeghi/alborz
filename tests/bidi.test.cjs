const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');
const vm = require('node:vm');

const script = fs.readFileSync(path.join(__dirname, '../templates/assets/editor.js'), 'utf8');

function fixture() {
	const on = el => Object.assign(el, {listeners: {}, addEventListener(type, fn) { (el.listeners[type] ??= []).push(fn); }});
	const fire = (target, type, props = {}) => {
		const event = {type, target, defaultPrevented: false, preventDefault() { this.defaultPrevented = true; }, ...props};
		(target.listeners?.[type] ?? []).forEach(fn => fn(event));
		return event;
	};
	const textarea = on({
		value: 'abc', defaultValue: 'abc', hidden: false, dataset: {caret: 'end'},
		selectionStart: 1, selectionEnd: 1, hasAttribute: () => false,
		focus() { document.activeElement = textarea; },
		setRangeText(text, start, end) {
			this.value = this.value.slice(0, start) + text + this.value.slice(end);
			this.selectionStart = this.selectionEnd = start + text.length;
		},
		dispatchEvent(event) { fire(this, event.type, event); },
	});
	const holder = on({hidden: true, children: [], innerHTML: '', contains: () => false});
	const bidiButton = on({hidden: true});
	const toolbar = on({
		classList: {add() {}, remove() {}},
		querySelector: selector => selector === '[data-bidi-menu]' ? bidiButton : null,
		querySelectorAll: () => [],
	});
	const htmlInput = {value: '', disabled: true};
	const toggle = on({setAttribute() {}});
	const parts = {'textarea.body': textarea, '.editor': holder, '.editor-toolbar': toolbar, 'input[name=html]': htmlInput, '[data-editor-toggle]': toggle};
	const form = on({dataset: {localImage: '^/compose/'}, querySelector: selector => parts[selector]});
	const document = {activeElement: null, getElementById: id => id === 'compose-form' ? form : null};
	class Squire {
		setHTML() {}
		addEventListener() {}
		hasFormat() { return false; }
		moveCursorToEnd() {}
		focus() {}
		destroy() {}
	}
	vm.runInNewContext(script, {
		window: {Squire}, Squire, matchMedia: () => ({matches: false}), document,
		Event: class { constructor(type, init) { Object.assign(this, {type}, init); } },
	}, {filename: 'editor.js'});
	return {form, toolbar, textarea, bidiButton, fire};
}

test('the bidi menu is only shown once the script can insert marks', () => {
	const f = fixture();
	assert.equal(f.bidiButton.hidden, false);
});

test('choosing RLM inserts an invisible right-to-left mark at the caret', () => {
	const f = fixture();
	const mark = {dataset: {mark: 'RLM'}, closest: () => null};
	const event = f.fire(f.toolbar, 'click', {target: {closest: selector => selector === '[data-mark]' ? mark : null}});
	assert.equal(event.defaultPrevented, true);
	assert.equal(f.textarea.value, 'a\u200Fbc');
	assert.equal(f.textarea.selectionStart, 2);
});

test('Ctrl+Alt+L inserts an LRM in the body, and outside it does nothing', () => {
	const f = fixture();
	f.fire(f.form, 'keydown', {ctrlKey: true, altKey: true, code: 'KeyL'});
	assert.equal(f.textarea.value, 'abc', 'the shortcut is ignored when the body has no focus');
	f.textarea.focus();
	const event = f.fire(f.form, 'keydown', {ctrlKey: true, altKey: true, code: 'KeyL'});
	assert.equal(event.defaultPrevented, true);
	assert.equal(f.textarea.value, 'a\u200Ebc');
});
