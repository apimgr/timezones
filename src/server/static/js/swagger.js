const swaggerRoot = document.getElementById('swagger-ui');

if (swaggerRoot && window.SwaggerUIBundle) {
  window.SwaggerUIBundle({
    url: swaggerRoot.dataset.specUrl,
    dom_id: '#swagger-ui',
    deepLinking: true,
    displayRequestDuration: true,
    validatorUrl: null,
    presets: [window.SwaggerUIBundle.presets.apis, window.SwaggerUIStandalonePreset],
    layout: 'StandaloneLayout',
  });
}
