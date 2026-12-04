const runGraphQLButton = document.getElementById('graphql-run');
const graphQLQuery = document.getElementById('graphql-query');
const graphQLResult = document.getElementById('graphql-result');

if (runGraphQLButton && graphQLQuery && graphQLResult) {
  runGraphQLButton.addEventListener('click', async () => {
    runGraphQLButton.disabled = true;
    graphQLResult.textContent = 'Loading…';
    try {
      const endpoint = document.querySelector('[data-js-graphql]')?.dataset.endpoint;
      if (!endpoint) throw new Error('GraphQL endpoint is unavailable');
      const response = await fetch(endpoint, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ query: graphQLQuery.value }),
      });
      const result = await response.json();
      graphQLResult.textContent = JSON.stringify(result, null, 2);
    } catch (error) {
      graphQLResult.textContent = `Request failed: ${error.message}`;
    } finally {
      runGraphQLButton.disabled = false;
    }
  });
}
