const menuCheckbox = document.getElementById('nav-toggle');
const navigation = document.querySelector('.nav-links');
const navigationPanel = document.getElementById('nav-panel');
const menuToggle = document.querySelector('.nav-toggle');

document.querySelectorAll('[data-indeterminate]').forEach((control) => {
  if (control instanceof HTMLInputElement && control.type === 'checkbox') {
    control.indeterminate = true;
  }
});

function updateNavigationMode() {
  if (!navigation) return;
  const overflow = window.matchMedia('(min-width: 768px)').matches
    && navigation.scrollWidth > navigation.clientWidth;
  document.documentElement.classList.toggle('nav-collapsed', overflow);
}

function setNavigationOpen(open) {
  if (!menuCheckbox) return;
  menuCheckbox.checked = open;
  menuToggle?.setAttribute('aria-expanded', String(open));
  if (open) {
    navigationPanel?.querySelector('a')?.focus();
  } else if (navigationPanel?.contains(document.activeElement)) {
    menuCheckbox.focus();
  }
}

if (menuCheckbox && navigationPanel) {
  menuCheckbox.addEventListener('change', () => {
    setNavigationOpen(menuCheckbox.checked);
  });

  document.addEventListener('keydown', (event) => {
    if (!menuCheckbox.checked) return;
    if (event.key === 'Escape') {
      event.preventDefault();
      setNavigationOpen(false);
      return;
    }
    if (event.key !== 'Tab') return;

    const controls = [...navigationPanel.querySelectorAll('a[href], button:not(:disabled), [tabindex]:not([tabindex="-1"])')];
    if (controls.length === 0) return;
    const first = controls[0];
    const last = controls[controls.length - 1];
    if (event.shiftKey && document.activeElement === first) {
      event.preventDefault();
      last.focus();
    } else if (!event.shiftKey && document.activeElement === last) {
      event.preventDefault();
      first.focus();
    }
  });

  updateNavigationMode();
  window.addEventListener('resize', updateNavigationMode, { passive: true });
  document.fonts?.ready.then(updateNavigationMode);
}

function copyText(text) {
  if (navigator.clipboard?.writeText) return navigator.clipboard.writeText(text);
  const field = document.createElement('textarea');
  field.value = text;
  field.setAttribute('readonly', '');
  field.style.position = 'fixed';
  field.style.opacity = '0';
  document.body.append(field);
  field.select();
  const copied = document.execCommand('copy');
  field.remove();
  return copied ? Promise.resolve() : Promise.reject(new Error('Clipboard unavailable'));
}

document.addEventListener('click', async (event) => {
  const button = event.target.closest('.copy-btn');
  if (!button) return;
  const target = button.dataset.copyTarget
    ? document.getElementById(button.dataset.copyTarget)
    : null;
  const text = button.dataset.copy || target?.textContent || button.previousElementSibling?.textContent;
  if (!text) return;

  try {
    await copyText(text.trim());
  } catch (_) {
    return;
  }

  const label = button.querySelector('.copy-text');
  const icon = button.querySelector('.copy-icon');
  const originals = [];
  if (label) {
    originals.push([label, label.textContent]);
    label.textContent = button.dataset.copiedLabel || 'Copied!';
  }
  if (icon) {
    originals.push([icon, icon.textContent]);
    icon.textContent = '✓';
  }
  if (!label && !icon) {
    originals.push([button, button.textContent]);
    button.textContent = `✓ ${button.dataset.copiedLabel || 'Copied!'}`;
  }
  button.classList.add('is-copied');

  const tokenValue = button.closest('[data-owner-token]') || button.previousElementSibling;
  const ownerToken = tokenValue?.dataset.ownerTokenKind === 'primary' ? tokenValue.dataset.ownerToken : '';
  if (ownerToken) {
    try {
      localStorage.setItem(ownerTokenStorageKey, ownerToken);
    } catch (_) {
      // Storage is an optional convenience; the HttpOnly cookie remains authoritative.
    }
  }

  window.setTimeout(() => {
    originals.forEach(([element, original]) => { element.textContent = original; });
    button.classList.remove('is-copied');
  }, 2000);
});

const ownerTokenStorageKey = 'timezones_owner_token_wxaarpwb';
const mainBaseURL = document.querySelector('meta[name="base-url"]')?.content || '';
const THEMES = ['dark', 'light', 'auto'];
const nextTheme = (current) => THEMES[(THEMES.indexOf(current) + 1) % THEMES.length];

document.querySelectorAll('.theme-toggle-form').forEach((form) => {
  form.addEventListener('submit', async (event) => {
    event.preventDefault();
    const live = (document.documentElement.className.match(/\btheme-(dark|light|auto)\b/) || [])[1] || 'dark';
    const next = nextTheme(live);
    form.elements.theme.value = next;
    try {
      const response = await fetch(form.action, {
        method: 'POST',
        body: new FormData(form),
        credentials: 'same-origin',
        redirect: 'manual',
      });
      if (!response.ok && response.type !== 'opaqueredirect') throw new Error(String(response.status));
      document.documentElement.classList.remove(...THEMES.map((theme) => `theme-${theme}`));
      document.documentElement.classList.add(`theme-${next}`);
      form.elements.theme.value = nextTheme(next);
    } catch (_) {
      form.submit();
    }
  });
});

const restoreTokenInput = document.getElementById('restore-primary-token');
if (restoreTokenInput) {
  try {
    restoreTokenInput.value = localStorage.getItem(ownerTokenStorageKey) || '';
  } catch (_) {
    // Browser storage is optional; the restore form remains available.
  }
}

async function clearLocalTokenCopies() {
  try {
    localStorage.removeItem(ownerTokenStorageKey);
  } catch (_) {
    // The server also clears site storage in its redirect response.
  }
  if (typeof indexedDB === 'undefined' || typeof indexedDB.databases !== 'function') return;
  try {
    const databases = await indexedDB.databases();
    for (const database of databases) {
      if (database.name && /private|token/i.test(database.name)) indexedDB.deleteDatabase(database.name);
    }
  } catch (_) {
    return;
  }
}

document.addEventListener('submit', (event) => {
  const action = new URL(event.target.action, window.location.href).pathname;
  const path = mainBaseURL && action.startsWith(`${mainBaseURL}/`) ? action.slice(mainBaseURL.length) : action;
  if (path === '/server/preferences/token/forget' || path === '/server/preferences/token/revoke') {
    clearLocalTokenCopies();
  }
});

async function cacheOfflineStrings() {
  if (!('caches' in window)) return;
  const readMeta = (name) => document.querySelector(`meta[name="${name}"]`)?.content || '';
  const cacheName = readMeta('offline-strings-cache');
  if (!cacheName) return;
  const strings = {
    lang: document.documentElement.lang || 'en',
    dir: document.documentElement.dir || 'ltr',
    title: readMeta('offline-title'),
    heading: readMeta('offline-heading'),
    message: readMeta('offline-message'),
    unavailable_title: readMeta('offline-unavailable-title'),
    unavailable_heading: readMeta('offline-unavailable-heading'),
    unavailable_message: readMeta('offline-unavailable-message'),
    reload: readMeta('offline-reload'),
  };
  try {
    const cache = await caches.open(cacheName);
    await cache.put(`${mainBaseURL}/offline-strings.json`, new Response(JSON.stringify(strings), {
      headers: { 'Content-Type': 'application/json; charset=utf-8' },
    }));
  } catch (_) {
    return;
  }
}

let updateAccepted = false;
let reloading = false;

function reloadOnce() {
  if (reloading) return;
  reloading = true;
  window.location.reload();
}

document.querySelectorAll('[data-js-cookie-preferences]').forEach(link => {
  link.addEventListener('click', event => {
    const dialog = document.getElementById('cookie-preferences-modal');
    if (!dialog || typeof dialog.showModal !== 'function') return;
    event.preventDefault();
    dialog.showModal();
  });
});

function applyServiceWorkerUpdate(registration) {
  updateAccepted = true;
  if (!registration.waiting) {
    reloadOnce();
    return;
  }
  registration.waiting.postMessage({ type: 'SKIP_WAITING' });
  window.setTimeout(reloadOnce, 5000);
}

function showUpdateNotification(registration) {
  const installed = window.matchMedia('(display-mode: standalone)').matches || window.navigator.standalone === true;
  if (!installed) {
    registration.waiting?.postMessage({ type: 'SKIP_WAITING' });
    return;
  }
  const dock = document.getElementById('banner-dock');
  if (!dock || dock.querySelector('[data-update-banner]')) return;
  const banner = document.createElement('div');
  banner.className = 'site-banner site-banner-info';
  banner.setAttribute('data-update-banner', '');
  const label = document.createElement('span');
  label.className = 'site-banner-text';
  label.textContent = dock.dataset.updateAvailable;
  const updateButton = document.createElement('button');
  updateButton.className = 'btn btn-primary btn-sm';
  updateButton.type = 'button';
  updateButton.textContent = dock.dataset.updateNow;
  updateButton.addEventListener('click', () => applyServiceWorkerUpdate(registration));
  const laterButton = document.createElement('button');
  laterButton.className = 'btn btn-secondary btn-sm';
  laterButton.type = 'button';
  laterButton.textContent = dock.dataset.updateLater;
  laterButton.addEventListener('click', () => banner.remove());
  banner.append(label, updateButton, laterButton);
  dock.appendChild(banner);
}

if ('serviceWorker' in navigator) {
  const offlineVariant = document.querySelector('meta[name="offline-variant"]')?.content;
  const notifyOfflineVariant = () => {
    if (offlineVariant && navigator.serviceWorker.controller) {
      navigator.serviceWorker.controller.postMessage({ type: 'OFFLINE_VARIANT', variant: offlineVariant });
    }
  };
  notifyOfflineVariant();
  navigator.serviceWorker.addEventListener('controllerchange', notifyOfflineVariant);
  window.addEventListener('load', async () => {
    const workerRequired = document.querySelector('meta[name="service-worker"][content="required"]') !== null;
    const installed = window.matchMedia('(display-mode: standalone)').matches || window.navigator.standalone === true;
    if (!installed && !workerRequired) {
      try {
        const registrations = await navigator.serviceWorker.getRegistrations();
        await Promise.all(registrations
          .filter(registration => registration.scope.startsWith(new URL(`${mainBaseURL}/`, window.location.href).href))
          .map(registration => registration.unregister()));
        const names = await caches.keys();
        await Promise.all(names.filter(name => name.startsWith('timezones-')).map(name => caches.delete(name)));
      } catch (_) {
        return;
      }
      return;
    }
    await cacheOfflineStrings();
    try {
      const registration = await navigator.serviceWorker.register(`${mainBaseURL}/sw.js`, { scope: `${mainBaseURL}/`, updateViaCache: 'none' });
      notifyOfflineVariant();
      if (registration.waiting && navigator.serviceWorker.controller) {
        updateAccepted = true;
        registration.waiting.postMessage({ type: 'SKIP_WAITING' });
      }
      const checkForUpdate = () => registration.update().catch(() => {});
      checkForUpdate();
      document.addEventListener('visibilitychange', () => {
        if (document.visibilityState === 'visible') checkForUpdate();
      });
      window.addEventListener('online', checkForUpdate);
      window.setInterval(checkForUpdate, 60 * 60 * 1000);
      registration.addEventListener('updatefound', () => {
        const worker = registration.installing;
        worker?.addEventListener('statechange', () => {
          if (worker.state === 'installed' && navigator.serviceWorker.controller) {
            showUpdateNotification(registration);
          }
        });
      });
    } catch (_) {
      return;
    }
  });

  navigator.serviceWorker.addEventListener('controllerchange', () => {
    if (updateAccepted) reloadOnce();
  });
}
