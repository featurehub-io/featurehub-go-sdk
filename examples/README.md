Examples
========

Examples of how to use the FeatureHub GoLang SDK

- [todo-server](./todo-server): A standard todo service, reading features through OpenFeature, which is used across the SDKs to prove SDK functionality with Streaming and Polling. It has many users, so it needs a client-evaluated API key (one with a `*`).
- [todo-server-tests](./todo-server-tests): The FeatureHub todo-server end-to-end tests, written with the Go SDK. They
  change features with the Go feature updater, watch for each change with a Go provider, and check that a todo server
  (in any language) picks it up. Run them against a running todo server and FeatureHub with
  `FEATUREHUB_EDGE_URL=... FEATUREHUB_CLIENT_API_KEY=... go test -tags e2e ./examples/todo-server-tests/`
  (`-run TestTodoAPI` for the todo-api scenarios, `-run TestFeatureHubOnly` for the updater and locking ones). Set
  `FEATUREHUB_CONNECT_INTERVAL` (e.g. `5s`) when the todo server polls, and `APP_SERVER_URL` if it isn't on
  `http://localhost:8099`.
