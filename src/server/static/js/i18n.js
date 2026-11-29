const baseURL = document.querySelector('meta[name="base-url"]')?.content || '';

window.TimezonesLocaleReady = Promise.all([
  fetch(`${baseURL}/locales/${document.documentElement.lang || 'en'}.json`, { credentials: 'same-origin' }),
  fetch(`${baseURL}/locales/en.json`, { credentials: 'same-origin' }),
])
  .then(async ([localeResponse, englishResponse]) => {
    if (!localeResponse.ok || !englishResponse.ok) throw new Error('locale request failed');
    window.TimezonesLocale = await localeResponse.json();
    window.TimezonesEnglishLocale = await englishResponse.json();
  })
  .catch(() => {
    window.TimezonesLocale = null;
  });

window.timezonesTranslate = (key, values = {}) => {
  const lookup = (catalog) => key.split('.').reduce((value, part) => value?.[part], catalog);
  let message = lookup(window.TimezonesLocale) || lookup(window.TimezonesEnglishLocale) || key;
  for (const [name, value] of Object.entries(values)) {
    message = message.replaceAll(`{${name}}`, value);
  }
  return message;
};
