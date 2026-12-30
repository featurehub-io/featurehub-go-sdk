package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	client "github.com/featurehub-io/featurehub-go-sdk/v2"
	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/snapshot"
	"github.com/gorilla/mux"
	"github.com/open-feature/go-sdk/openfeature"
	"github.com/sirupsen/logrus"
)

// Todo represents a single to-do item.
type Todo struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	Resolved bool   `json:"resolved"`
}

// store holds todos in memory, keyed by username.
var (
	store   = make(map[string][]*Todo)
	storeMu sync.RWMutex
)

// serveStrategiesWithoutContext makes /features answer a request with no query parameters with the features and
// their rollout strategies, for clients that evaluate them themselves (such as a Go snapshot provider without
// SendContext, which sends no context). Left false, such a request gets the features evaluated for an empty context,
// so those clients would get every feature's default value. The strategies expose every rule and its values, so
// only turn this on for trusted clients.
const serveStrategiesWithoutContext = false

// features is the OpenFeature client every handler reads features through.
var features *openfeature.Client

func main() {
	port := os.Getenv("PORT")
	if port == "" {
		port = "8099"
	}

	// the server address and SDK key come from FEATUREHUB_EDGE_URL and FEATUREHUB_CLIENT_API_KEY, and it streams
	// unless FEATUREHUB_CONNECT_INTERVAL (and FEATUREHUB_CONNECT_TYPE) choose polling
	provider := client.New("", "")
	provider.Logger.SetLevel(logrus.TraceLevel)
	provider.WithWaitForData(10 * time.Second)
	if !provider.ClientEvaluated() {
		// a server-evaluated key is for one user, and this server reads features for many
		log.Fatal("the todo server needs a client-evaluated API key (one with a *), in FEATUREHUB_CLIENT_API_KEY")
	}

	// connects to FeatureHub and waits for the first features
	if err := openfeature.SetProviderAndWait(provider); err != nil {
		log.Fatalf("Error connecting to FeatureHub: %s", err)
	}
	defer openfeature.Shutdown()
	features = openfeature.NewDefaultClient()

	// the features, evaluated for the context in the query (e.g. /features?targetingKey=fred&country=nz), for this
	// server's own clients, such as a browser using a FeatureHub JavaScript SDK pointed at it
	var snapshotOptions []snapshot.Option
	if serveStrategiesWithoutContext {
		snapshotOptions = append(snapshotOptions, snapshot.WithStrategiesWithoutContext())
	}

	log.Printf("Listening on :%s using %s with an interval of %s", port, provider.EdgeType(), provider.Timeout())
	log.Fatal(http.ListenAndServe(":"+port, newRouter(snapshot.NewHandler(provider, snapshotOptions...))))
}

// newRouter is the server's API, with featureSnapshots at /features. The CORS headers go around the router, not in it: its
// own middleware only runs for the methods of its routes, so it would never see a preflight (OPTIONS) request for a todo.
func newRouter(featureSnapshots http.Handler) http.Handler {
	r := mux.NewRouter()

	r.Use(featureContextMiddleware)
	r.Use(loggingMiddleware)

	r.HandleFunc("/name/{name}", nameHandler).Methods(http.MethodGet)
	r.HandleFunc("/foo/{someId}", fooHandler).Methods(http.MethodGet)
	r.HandleFunc("/health/readiness", healthHandler).Methods(http.MethodGet)
	r.Handle("/features", featureSnapshots).Methods(http.MethodGet)
	r.HandleFunc("/todo/{user}", listTodoHandler).Methods(http.MethodGet)
	r.HandleFunc("/todo/{user}", createTodoHandler).Methods(http.MethodPost)
	r.HandleFunc("/todo/{user}", deleteUserHandler).Methods(http.MethodDelete)
	r.HandleFunc("/todo/{user}/{id}/resolve", resolveHandler).Methods(http.MethodPut)
	r.HandleFunc("/todo/{user}/{id}", deleteTodoHandler).Methods(http.MethodDelete)

	return corsMiddleware(r)
}

// featureContextMiddleware puts the user named in the path into OpenFeature's transaction context, so every
// feature read during the request is evaluated for them.
func featureContextMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		vars := mux.Vars(r)
		user := vars["user"]
		if user == "" {
			user = vars["name"]
		}
		if user != "" {
			r = r.WithContext(openfeature.WithTransactionContext(r.Context(), openfeature.NewEvaluationContext(user, nil)))
		}
		next.ServeHTTP(w, r)
	})
}

// loggingMiddleware logs the HTTP method and path for every incoming request.
func loggingMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		log.Printf("%s %s", r.Method, r.URL.Path)
		next.ServeHTTP(w, r)
	})
}

// corsMiddleware adds CORS headers to every response, and answers preflight requests.
func corsMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, OPTIONS")
		// If-None-Match is sent to /features, whose ETag scripts need to read
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type, If-None-Match")
		w.Header().Set("Access-Control-Expose-Headers", "ETag")
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusOK)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// nameHandler returns "HELLO WORLD" or "hello world" depending on FEATURE_TITLE_TO_UPPERCASE.
func nameHandler(w http.ResponseWriter, r *http.Request) {
	if uppercase, _ := features.BooleanValue(r.Context(), "FEATURE_TITLE_TO_UPPERCASE", false, openfeature.EvaluationContext{}); uppercase {
		fmt.Fprint(w, "HELLO WORLD")
	} else {
		fmt.Fprint(w, "hello world")
	}
}

// fooHandler echoes the path parameter as JSON.
func fooHandler(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"echo": mux.Vars(r)["someId"]})
}

// healthHandler reports readiness based on whether FeatureHub has delivered data.
func healthHandler(w http.ResponseWriter, r *http.Request) {
	status := readiness(features.State())
	w.WriteHeader(status)
	if status == http.StatusOK {
		fmt.Fprint(w, "OK")
	}
}

// readiness is the status for a provider's state. A stale provider still serves the features it has, so the server is
// ready: taking every instance out of service because FeatureHub retired an environment would be an outage.
func readiness(state openfeature.State) int {
	if state == openfeature.ReadyState || state == openfeature.StaleState {
		return http.StatusOK
	}
	return http.StatusInternalServerError
}

// listTodoHandler returns the todo list for a user with feature-processed titles.
func listTodoHandler(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, todoList(r.Context(), mux.Vars(r)["user"]))
}

type createRequest struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	Resolved bool   `json:"resolved"`
}

// createTodoHandler adds a new todo for a user.
func createTodoHandler(w http.ResponseWriter, r *http.Request) {
	user := mux.Vars(r)["user"]

	var req createRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Title == "" {
		w.WriteHeader(http.StatusBadRequest)
		return
	}

	storeMu.Lock()
	store[user] = append(userTodos(user), &Todo{ID: req.ID, Title: req.Title, Resolved: req.Resolved})
	storeMu.Unlock()

	writeJSON(w, http.StatusCreated, todoList(r.Context(), user))
}

// resolveHandler marks a specific todo as resolved.
func resolveHandler(w http.ResponseWriter, r *http.Request) {
	vars := mux.Vars(r)
	user, id := vars["user"], vars["id"]

	storeMu.Lock()
	found := false
	for _, todo := range userTodos(user) {
		if todo.ID == id {
			todo.Resolved = true
			found = true
			break
		}
	}
	storeMu.Unlock()

	if !found {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	writeJSON(w, http.StatusOK, todoList(r.Context(), user))
}

// deleteTodoHandler removes a specific todo.
func deleteTodoHandler(w http.ResponseWriter, r *http.Request) {
	vars := mux.Vars(r)
	user, id := vars["user"], vars["id"]

	storeMu.Lock()
	todos := userTodos(user)
	found := false
	for i, todo := range todos {
		if todo.ID == id {
			store[user] = append(todos[:i], todos[i+1:]...)
			found = true
			break
		}
	}
	storeMu.Unlock()

	if !found {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	writeJSON(w, http.StatusOK, todoList(r.Context(), user))
}

// deleteUserHandler removes all todos for a user.
func deleteUserHandler(w http.ResponseWriter, r *http.Request) {
	user := mux.Vars(r)["user"]

	storeMu.Lock()
	delete(store, user)
	storeMu.Unlock()

	w.WriteHeader(http.StatusNoContent)
}

// todoList returns a user's todos with feature-flag-processed titles. Features are evaluated for the user in the
// request's transaction context.
func todoList(ctx context.Context, user string) []Todo {
	storeMu.RLock()
	todos := userTodos(user)
	result := make([]Todo, 0, len(todos))
	for _, todo := range todos {
		result = append(result, Todo{
			ID:       todo.ID,
			Title:    processTitle(ctx, todo.Title),
			Resolved: todo.Resolved,
		})
	}
	storeMu.RUnlock()

	return result
}

// hasValue reports whether a feature was read and has a value set (FeatureHub features with no value are
// reported with the DISABLED reason):
func hasValue(details openfeature.ResolutionDetail, err error) bool {
	return err == nil && details.Reason != openfeature.DisabledReason
}

// processTitle applies active feature flags to a todo title.
//
//   - FEATURE_STRING: if set, appends the string value to "buy" todos.
//   - FEATURE_NUMBER: if set, appends the number value to "pay" todos (the shortest decimal that reads back as it,
//     with no fraction for a whole number, as the todo-server tests expect).
//   - FEATURE_JSON:   if set, appends json["foo"] to "find" todos.
//   - FEATURE_TITLE_TO_UPPERCASE: if enabled, uppercases the final title.
func processTitle(ctx context.Context, title string) string {
	newTitle := title
	noAttributes := openfeature.EvaluationContext{}

	if str, err := features.StringValueDetails(ctx, "FEATURE_STRING", "", noAttributes); hasValue(str.ResolutionDetail, err) && title == "buy" {
		newTitle = fmt.Sprintf("%s %s", title, str.Value)
	}

	if num, err := features.FloatValueDetails(ctx, "FEATURE_NUMBER", 0, noAttributes); hasValue(num.ResolutionDetail, err) && title == "pay" {
		newTitle = fmt.Sprintf("%s %g", title, num.Value)
	}

	if obj, err := features.ObjectValueDetails(ctx, "FEATURE_JSON", nil, noAttributes); hasValue(obj.ResolutionDetail, err) && title == "find" {
		if fields, ok := obj.Value.(map[string]any); ok {
			if foo, ok := fields["foo"]; ok {
				newTitle = fmt.Sprintf("%s %v", title, foo)
			}
		}
	}

	if uppercase, _ := features.BooleanValue(ctx, "FEATURE_TITLE_TO_UPPERCASE", false, noAttributes); uppercase {
		newTitle = strings.ToUpper(newTitle)
	}

	return newTitle
}

// userTodos returns the slice of todos for a user, empty if there are none. It never changes the store, so
// reading it only takes storeMu's read lock.
func userTodos(user string) []*Todo {
	return store[user]
}

func writeJSON(w http.ResponseWriter, status int, v interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v) //nolint:errcheck
}
