/* farm 登录页：密码换 HttpOnly Cookie，成功后回控制台。 */
'use strict';

const $ = (sel) => document.querySelector(sel);

function applyTheme(t) {
  document.documentElement.dataset.theme = t;
  try { localStorage.setItem('farm-theme', t); } catch {}
}

function initTheme() {
  const q = new URLSearchParams(location.search).get('theme');
  if (q === 'dark' || q === 'light') {
    applyTheme(q);
    return;
  }
  let mode = '';
  try { mode = localStorage.getItem('farm-theme-mode') || ''; } catch {}
  const dark = window.matchMedia && window.matchMedia('(prefers-color-scheme: dark)').matches;
  applyTheme(mode === 'dark' || mode === 'light' ? mode : mode === 'system' ? (dark ? 'dark' : 'light') : (dark ? 'dark' : 'light'));
}

function showError(msg) {
  const box = $('#login-error');
  box.textContent = msg;
  box.hidden = false;
  box.classList.remove('shake');
  void box.offsetWidth;
  box.classList.add('shake');
}

function safeNext() {
  const next = new URLSearchParams(location.search).get('next') || '';
  return next.startsWith('/') && !next.startsWith('//') ? next : '/';
}

async function submit(e) {
  e.preventDefault();
  const input = $('#login-password');
  const btn = $('#login-submit');
  const password = input.value;
  if (!password) {
    showError('请输入访问密码');
    input.focus();
    return;
  }
  $('#login-error').hidden = true;
  btn.disabled = true;
  btn.textContent = '登录中…';
  try {
    const res = await fetch('/api/login', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ password, remember: $('#login-remember').checked }),
    });
    let data = null;
    try { data = await res.json(); } catch {}
    if (!res.ok) {
      showError((data && data.error) || '登录失败，请重试');
      if (res.status === 403) {
        input.select();
      }
      return;
    }
    location.replace(safeNext());
  } catch {
    showError('连不上面板，请确认 farm ui 还在运行');
  } finally {
    btn.disabled = false;
    btn.textContent = '登录';
  }
}

function init() {
  initTheme();
  $('#login-form').addEventListener('submit', submit);
  $('#login-reveal').addEventListener('click', () => {
    const input = $('#login-password');
    const reveal = input.type === 'password';
    input.type = reveal ? 'text' : 'password';
    $('#login-reveal').textContent = reveal ? '隐藏' : '显示';
    $('#login-reveal').setAttribute('aria-label', reveal ? '隐藏密码' : '显示密码');
    input.focus();
  });
  $('#login-theme').addEventListener('click', () => {
    applyTheme(document.documentElement.dataset.theme === 'dark' ? 'light' : 'dark');
  });
}

init();
