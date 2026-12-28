// @license magnet:?xt=urn:btih:d3d9a9a6595521f9666a5e94cc830dab83b65699&dn=expat.txt Expat
"use strict";

// A block of its own: compose.js shares the page and its names.
{
const form = document.getElementById("compose-form");
const textarea = form && form.querySelector("textarea.body");
const holder = form && form.querySelector(".editor");
const toolbar = form && form.querySelector(".editor-toolbar");
const htmlInput = form && form.querySelector("input[name=html]");
const toggle = form && form.querySelector("[data-editor-toggle]");

if (form && textarea && holder && toolbar && htmlInput && toggle && window.Squire) {
	let editor = null;
	const bidiButton = toolbar.querySelector && toolbar.querySelector("[data-bidi-menu]");
	if (bidiButton) {
		bidiButton.hidden = false;
	}

	// Invisible direction marks, for a paragraph that starts with Latin text but is meant RTL (or vice versa).
	const insertMark = text => {
		if (editor) {
			editor.insertPlainText(text, false);
			editor.focus();
			return;
		}
		textarea.focus();
		const start = textarea.selectionStart ?? textarea.value.length;
		const end = textarea.selectionEnd ?? start;
		if (!document.execCommand || !document.execCommand("insertText", false, text)) {
			if (textarea.setRangeText) {
				textarea.setRangeText(text, start, end, "end");
			} else {
				textarea.value = textarea.value.slice(0, start) + text + textarea.value.slice(end);
			}
		}
		if (textarea.dispatchEvent) {
			const ev = typeof Event === "function" ? new Event("input", {bubbles: true}) : {type: "input", bubbles: true};
			textarea.dispatchEvent(ev);
		}
	};

	// The tags the server keeps; pasted markup is reduced to these.
	const allowed = { P: 1, DIV: 1, BR: 1, B: 1, STRONG: 1, I: 1, EM: 1, U: 1, S: 1, UL: 1, OL: 1, LI: 1, BLOCKQUOTE: 1, A: 1, IMG: 1 };
	// Only images alborz holds survive (ADR 40).
	const localImage = new RegExp(form.dataset.localImage);
	const shownTypes = ["image/png", "image/jpeg", "image/gif", "image/webp"];
	const sanitize = html => {
		const doc = new DOMParser().parseFromString(html, "text/html");
		const frag = document.createDocumentFragment();
		const copy = (from, to) => {
			for (const node of from.childNodes) {
				if (node.nodeType === Node.TEXT_NODE) {
					to.appendChild(document.createTextNode(node.data));
				} else if (node.nodeType === Node.ELEMENT_NODE) {
					if (node.tagName === "SCRIPT" || node.tagName === "STYLE") {
						continue;
					}
					if (!allowed[node.tagName]) {
						copy(node, to);
						continue;
					}
					if (node.tagName === "IMG") {
						if (localImage.test(node.getAttribute("src") || "")) {
							const img = document.createElement("img");
							img.setAttribute("src", node.getAttribute("src"));
							img.setAttribute("alt", node.getAttribute("alt") || "");
							to.appendChild(img);
						}
						continue;
					}
					const el = document.createElement(node.tagName);
					if (node.tagName === "A" && /^(https?:|mailto:)/i.test(node.getAttribute("href") || "")) {
						el.setAttribute("href", node.getAttribute("href"));
					}
					const dir = node.getAttribute("dir");
					if (dir === "ltr" || dir === "rtl" || (dir === "auto" && node.tagName !== "UL" && node.tagName !== "OL")) {
						el.setAttribute("dir", dir);
					}
					copy(node, el);
					to.appendChild(el);
				}
			}
		};
		copy(doc.body, frag);
		return frag;
	};

	// Built as nodes so the browser escapes the text.
	const fromText = text => {
		const root = document.createElement("div");
		let target = root, para = [], quoted = false;
		const flush = () => {
			if (para.length === 0) {
				return;
			}
			if (quoted !== (target !== root)) {
				target = quoted ? root.appendChild(document.createElement("blockquote")) : root;
			}
			const p = target.appendChild(document.createElement("p"));
			p.dir = "auto";
			para.forEach((line, i) => i ? p.append(document.createElement("br"), line) : p.append(line));
			para = [];
		};
		for (const raw of text.replace(/\r\n/g, "\n").split("\n")) {
			const q = /^>\s?/.test(raw);
			const line = q ? raw.replace(/^>\s?/, "") : raw;
			if (line === "" || q !== quoted) {
				flush();
				quoted = q;
				if (line === "") {
					continue;
				}
			}
			para.push(line);
		}
		flush();
		return root.innerHTML;
	};

	const toText = root => {
		const lines = [];
		const walk = (node, prefix) => {
			for (const child of node.children) {
				if (child.tagName === "BLOCKQUOTE") {
					walk(child, prefix + "> ");
				} else if (child.tagName === "UL" || child.tagName === "OL") {
					let n = 0;
					for (const li of child.children) {
						n++;
						lines.push(prefix + (child.tagName === "OL" ? n + ". " : "- ") + li.innerText.trim());
					}
					lines.push(prefix.trimEnd());
				} else {
					lines.push(prefix + child.innerText.replace(/\n/g, "\n" + prefix));
					lines.push(prefix.trimEnd());
				}
			}
		};
		walk(root, "");
		return lines.join("\n").replace(/\n{3,}/g, "\n\n").trim() + "\n";
	};

	const open = html => {
		htmlInput.disabled = false;
		holder.hidden = false;
		toolbar.classList.add("is-on");
		textarea.hidden = true;
		editor = new Squire(holder, {
			blockTag: "P",
			blockAttributes: { dir: "auto" },
			sanitizeToDOMFragment: sanitize,
		});
		editor.setHTML(html);
		editor.addEventListener("pathChange", reflect);
		editor.addEventListener("select", reflect);
		placeCaret();
		// The hidden text field cannot keep the focus it was given; a touch screen gets none (helpers.js).
		if (textarea.hasAttribute("autofocus") && !matchMedia("(pointer: coarse)").matches) {
			editor.focus();
		}
		reflect();
		toggle.setAttribute("aria-pressed", "true");
	};

	// As the text field does (helpers.js): data-caret "start" writes above the quote,
	// "end" in the paragraph above the sign-off, or at the very end without one.
	const placeCaret = () => {
		if (textarea.dataset.caret === "start") {
			editor.moveCursorToStart();
			return;
		}
		const sign = [...holder.children].findLast(el => /^--[\s ]/.test(el.textContent));
		const before = sign && sign.previousElementSibling;
		if (!before || before.tagName !== "P") {
			editor.moveCursorToEnd();
			return;
		}
		const range = document.createRange();
		range.setStart(before, 0);
		editor.setSelection(range);
	};

	const close = () => {
		textarea.value = toText(holder);
		editor.destroy();
		editor = null;
		holder.innerHTML = "";
		holder.hidden = true;
		toolbar.classList.remove("is-on");
		textarea.hidden = false;
		htmlInput.disabled = true;
		toggle.setAttribute("aria-pressed", "false");
	};

	const reflect = () => {
		if (!editor) {
			return;
		}
		for (const button of toolbar.querySelectorAll("[data-act]")) {
			let on = false;
			switch (button.dataset.act) {
			case "bold": on = editor.hasFormat("B"); break;
			case "italic": on = editor.hasFormat("I"); break;
			case "list": on = editor.hasFormat("UL"); break;
			case "quote": on = editor.hasFormat("BLOCKQUOTE"); break;
			case "link": on = editor.hasFormat("A"); break;
			}
			button.setAttribute("aria-pressed", on ? "true" : "false");
		}
	};

	// Squire sets direction on the item, leaving the list's marker and indent on the wrong side.
	const listOfCaret = () => {
		const range = editor.getSelection();
		let node = range && range.startContainer;
		while (node && node !== holder) {
			if (node.tagName === "UL" || node.tagName === "OL") {
				return node;
			}
			node = node.parentNode;
		}
		return null;
	};
	const settleList = () => {
		const list = listOfCaret();
		if (!list) {
			return;
		}
		const item = list.querySelector("li[dir]");
		if (item) {
			list.setAttribute("dir", item.getAttribute("dir"));
		}
	};

	toolbar.addEventListener("click", ev => {
		const markButton = ev.target.closest && ev.target.closest("[data-mark]");
		if (markButton) {
			ev.preventDefault();
			const mark = markButton.dataset.mark === "RLM" ? "\u200F" : markButton.dataset.mark === "LRM" ? "\u200E" : "";
			if (mark) {
				insertMark(mark);
			}
			const pop = markButton.closest && markButton.closest("[popover]");
			if (pop && pop.hidePopover) {
				pop.hidePopover();
			}
			return;
		}
		const button = ev.target.closest("[data-act]");
		if (!button || !editor) {
			return;
		}
		ev.preventDefault();
		switch (button.dataset.act) {
		case "bold": editor.hasFormat("B") ? editor.removeBold() : editor.bold(); break;
		case "italic": editor.hasFormat("I") ? editor.removeItalic() : editor.italic(); break;
		case "list": editor.hasFormat("UL") ? editor.removeList() : editor.makeUnorderedList(); settleList(); break;
		case "quote": editor.hasFormat("BLOCKQUOTE") ? editor.decreaseQuoteLevel() : editor.increaseQuoteLevel(); break;
		case "link": {
			if (editor.hasFormat("A")) {
				editor.removeLink();
				break;
			}
			const url = window.prompt(button.dataset.prompt, editor.getSelectedText().trim());
			if (url) {
				editor.makeLink(url);
			}
			break;
		}
		case "rtl": editor.setTextDirection("rtl"); settleList(); break;
		case "ltr": editor.setTextDirection("ltr"); settleList(); break;
		case "clear": editor.removeAllFormatting(); break;
		}
		editor.focus();
		reflect();
	});

	form.addEventListener("keydown", ev => {
		if (!ev.ctrlKey || !ev.altKey) {
			return;
		}
		const key = (ev.code || ev.key || "").toLowerCase();
		const mark = key === "keyr" || key === "r" ? "\u200F" : key === "keyl" || key === "l" ? "\u200E" : "";
		if (!mark) {
			return;
		}
		const active = document.activeElement;
		const inBody = active === textarea || (editor && (active === holder || (holder.contains && holder.contains(active))));
		if (!inBody) {
			return;
		}
		ev.preventDefault();
		insertMark(mark);
	});

	// The picker (emoji.js) names the emoji; it goes in at the caret of the field that is shown.
	toolbar.addEventListener("emoji", ev => {
		if (editor) {
			editor.insertPlainText(ev.detail, false);
			editor.focus();
		} else {
			textarea.focus();
			// The command keeps the field's undo history; setRangeText ends it.
			if (!document.execCommand("insertText", false, ev.detail)) {
				textarea.setRangeText(ev.detail, textarea.selectionStart, textarea.selectionEnd, "end");
			}
		}
	});

	// Anything but images falls through to the page, which attaches it.
	const placeImages = (files, ev) => {
		const images = [...files].filter(f => shownTypes.includes(f.type));
		if (!editor || images.length === 0 || images.length !== files.length) {
			return;
		}
		ev.preventDefault();
		// Squire listens on the same element and would take it too.
		ev.stopImmediatePropagation();
		for (const file of images) {
			const body = new FormData();
			body.append("attachments", file);
			fetch(form.dataset.upload, { method: "POST", body: body })
				.then(resp => resp.json().then(data => ({ ok: resp.ok, data: data })))
				.then(({ ok, data }) => {
					if (!ok) {
						throw new Error(data.error);
					}
					editor.insertImage(data[0].src, { alt: file.name });
				})
				.catch(err => window.alert(err.message));
		}
	};
	holder.addEventListener("paste", ev => placeImages(ev.clipboardData.files, ev), true);
	holder.addEventListener("drop", ev => placeImages(ev.dataTransfer.files, ev), true);

	// An untouched reply opens on the original's HTML; a typed-in one keeps what was typed.
	const quoteHTML = document.getElementById("quote-html");
	toggle.addEventListener("click", ev => {
		ev.preventDefault();
		if (editor) {
			close();
		} else if (quoteHTML && textarea.value === textarea.defaultValue) {
			open(quoteHTML.innerHTML);
		} else {
			open(fromText(textarea.value));
		}
	});

	// Capture phase: filled before any other submit listener; the text serves clients without HTML and reopened drafts.
	form.addEventListener("submit", () => {
		if (editor) {
			htmlInput.value = editor.getHTML();
			textarea.value = toText(holder);
		}
	}, true);

	// A forward of HTML opens here; as text it would reach the next reader flattened.
	if (htmlInput.value) {
		open(htmlInput.value);
	} else if (quoteHTML && "open" in quoteHTML.dataset && textarea.value === textarea.defaultValue) {
		open(quoteHTML.innerHTML);
	}
}
}

// @license-end
