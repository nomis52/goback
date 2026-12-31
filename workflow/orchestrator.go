package workflow

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"strings"
	"sync"
	"time"
)

// Orchestrator manages the execution of activities with dependency resolution.
//
// Core guarantees:
// - Results are available immediately after AddActivity() in NotStarted state
// - All activities will have final results after Execute() completes
// - Thread-safe result access via GetAllResults()
// - Automatic dependency injection for activity fields and configuration
// - Circular dependency detection with error reporting
//
// See package documentation for complete usage patterns and examples.
type Orchestrator struct {
	config interface{}
	logger *slog.Logger

	// Factory-based dependency injection: type -> factory function
	// Factories create dependency instances during injection
	factories map[reflect.Type]factoryEntry

	// Core data structures using ActivityID as primary key
	activityMap     map[ActivityID]Activity      // Primary storage for activities
	dependencyMap   map[ActivityID][]ActivityID  // activity ID -> list of dependency IDs
	completionChans map[ActivityID]chan struct{} // activity ID -> completion signal (closed when done)
	resultMap       map[ActivityID]*Result       // activity ID -> result (protected by mutex)
	order           []ActivityID                 // activity IDs in the order they were added

	// sequential is set by WithSequentialExecution. previous and initErrors are only
	// filled in when it is.
	sequential bool
	previous   map[ActivityID]ActivityID // activity ID -> the activity added just before it
	initErrors map[ActivityID]error      // activity ID -> error returned by Init

	// stateObserver, if set, is called whenever an activity transitions to a new
	// execution state. It enables cross-cutting concerns (metrics, tracing) without
	// coupling the orchestrator to those packages.
	stateObserver ActivityStateObserver

	mu sync.RWMutex
}

// activityInterface is the reflected type of Activity.
var activityInterface = reflect.TypeFor[Activity]()

// ActivityStateObserver is notified whenever an activity transitions to a new
// execution state during Execute(). It receives the activity's latest Result,
// which carries the new State along with timing and error details. It is called
// synchronously from the activity's goroutine, so implementations must be
// non-blocking and safe for concurrent use across activities. The Result must be
// treated as read-only.
type ActivityStateObserver func(ActivityID, *Result)

// Factory creates a dependency instance for a specific activity.
// The activityID parameter can be used to create activity-specific instances,
// or ignored to create shared instances.
//
// Example - Shared dependency:
//
//	Shared(pbsClient)  // Helper for: func(_ ActivityID) *pbsclient.Client { return pbsClient }
//
// Example - Per-activity dependency:
//
//	func(id ActivityID) *slog.Logger {
//	    return logger.With(slog.String("activity", id.String()))
//	}
type Factory[T any] func(activityID ActivityID) T

// Shared creates a factory that returns the same instance for all activities.
// This is a convenience helper for the common case of shared dependencies.
//
// Example:
//
//	o.Provide(Shared(ipmiController))
//	o.Provide(Shared(pbsClient))
func Shared[T any](instance T) Factory[T] {
	return func(_ ActivityID) T {
		return instance
	}
}

// factoryEntry stores a type-erased factory for runtime use
type factoryEntry struct {
	outputType reflect.Type
	fn         func(ActivityID) any
}

// OrchestratorOption is a function that configures an Orchestrator
type OrchestratorOption func(*Orchestrator)

// WithLogger sets a custom logger for the orchestrator
func WithLogger(logger *slog.Logger) OrchestratorOption {
	return func(o *Orchestrator) {
		o.logger = logger.With("component", "orchestrator")
	}
}

// WithConfig sets the configuration for the orchestrator
func WithConfig(config interface{}) OrchestratorOption {
	return func(o *Orchestrator) {
		o.config = config
	}
}

// WithSequentialExecution makes the orchestrator run its activities one at a time, in the
// order they were added, and keeps failures local to the activity they happen in:
//
//   - An activity starts once the one before it is done, whether or not that succeeded.
//     Only the activities that depend on a failed one are Skipped.
//   - An activity whose Init fails doesn't stop the others. When its turn comes it is
//     Completed with the Init error, without calling its Execute.
//   - Execute returns the errors of all activities rather than just the first.
//
// An activity must be added after the ones it depends on.
func WithSequentialExecution() OrchestratorOption {
	return func(o *Orchestrator) {
		o.sequential = true
	}
}

// SetActivityStateObserver registers an observer that is notified of every
// activity state transition during Execute(). See ActivityStateObserver.
// It must be called before Execute(); passing nil clears any existing observer.
func (o *Orchestrator) SetActivityStateObserver(observer ActivityStateObserver) {
	o.stateObserver = observer
}

// NewOrchestrator creates a new orchestrator instance with optional configuration
func NewOrchestrator(opts ...OrchestratorOption) *Orchestrator {
	o := &Orchestrator{
		logger:          slog.Default().With("component", "orchestrator"),
		factories:       make(map[reflect.Type]factoryEntry),
		activityMap:     make(map[ActivityID]Activity),
		dependencyMap:   make(map[ActivityID][]ActivityID),
		completionChans: make(map[ActivityID]chan struct{}),
		resultMap:       make(map[ActivityID]*Result),
	}

	// Apply options
	for _, opt := range opts {
		opt(o)
	}

	return o
}

// Provide registers a factory for creating dependencies of type T.
// The factory's return type determines which activity fields it satisfies.
// If multiple factories are registered for the same type, the last one wins.
//
// Example - Shared dependency:
//
//	workflow.Provide(o, workflow.Shared(ipmiController))
//	workflow.Provide(o, workflow.Shared(pbsClient))
//
// Example - Per-activity dependency:
//
//	workflow.Provide(o, func(id workflow.ActivityID) *slog.Logger {
//	    return logger.With(slog.String("activity", id.String()))
//	})
func Provide[T any](o *Orchestrator, factory Factory[T]) {
	// Get the type of T. For interface types, we need to use TypeFor since
	// reflect.TypeOf on a nil interface returns nil.
	outputType := reflect.TypeFor[T]()

	// Type-erase the factory for storage
	erasedFactory := func(activityID ActivityID) any {
		return factory(activityID)
	}

	o.factories[outputType] = factoryEntry{
		outputType: outputType,
		fn:         erasedFactory,
	}

	o.logger.Debug("registered factory", "type", outputType.String())
}

// AddActivity adds one or more activities to the orchestrator.
//
// IMPORTANT: Results are immediately available via GetAllResults() in NotStarted state.
// This allows callers to access result objects before Execute() is called.
//
// Returns an error if an activity of the same type already exists.
// Activity types are identified by their full module path + struct name to prevent collisions.
func (o *Orchestrator) AddActivity(activities ...Activity) error {
	for _, activity := range activities {
		id := GetActivityID(activity)

		// Check for duplicate activity type using map lookup (O(1))
		if _, exists := o.resultMap[id]; exists {
			return fmt.Errorf("activity of type %s already exists", id.String())
		}

		// Store in primary map-based storage
		o.activityMap[id] = activity

		// Immediately create result in NotStarted state
		o.resultMap[id] = &Result{State: NotStarted, Error: nil}
		o.order = append(o.order, id)
		o.logger.Debug("activity added with initial result", "activity_id", id.String())
	}

	o.logger.Debug("activities added", "count", len(activities), "total", len(o.activityMap))
	return nil
}

// Execute runs all activities with dependency resolution and proper error handling.
//
// BEHAVIOR CONTRACT:
// After Execute() returns (success or failure), every activity will have a final Result
// that accurately reflects what happened. Results progress through states:
// NotStarted -> Pending -> Running -> (Completed|Skipped)
//
// FINAL RESULT STATES:
// - NotStarted: Validation failed or circular dependency detected
// - Skipped: Dependency failed or context cancelled (Error field remains nil)
// - Completed: Activity's Execute() was called (Error contains Execute() return value)
//
// DEPENDENCY BEHAVIOR:
// - Activities wait for ALL dependencies to complete successfully
// - If any dependency fails, dependent activities are Skipped
// - Execution continues for remaining activities (fail-fast disabled)
// - Both named and unnamed dependencies establish execution ordering
//
// See package documentation for complete behavior specification.
func (o *Orchestrator) Execute(ctx context.Context) error {
	if len(o.activityMap) == 0 {
		o.logger.Info("no activities to execute")
		return nil
	}

	o.logger.Info("starting execution", "activity_count", len(o.activityMap))

	// 1. Build dependency graph and inject dependencies/config
	if err := o.buildDependencyGraph(); err != nil {
		o.logger.Error("dependency analysis failed", "error", err)
		// For circular dependencies, leave results in NotStarted state with no individual errors
		// For other validation failures, leave results in NotStarted state with no individual errors
		// (structural issues are not individual activity failures)
		if !strings.Contains(err.Error(), "circular dependency") {
			// Keep activities in NotStarted state with Error = nil for structural issues
		}
		return fmt.Errorf("dependency analysis failed: %w", err)
	}

	o.logger.Debug("dependency graph built successfully")

	if o.sequential {
		if err := o.buildSequence(); err != nil {
			return fmt.Errorf("dependency analysis failed: %w", err)
		}
	}

	// 2. Initialize all activities (using map iteration instead of slice)
	for id, activity := range o.activityMap {
		activityLogger := o.logger.With("activity_module", id.Module, "activity_type", id.Type, "activity_id", id.String())

		activityLogger.Debug("initializing activity")
		if err := activity.Init(); err != nil {
			activityLogger.Error("activity initialization failed", "error", err)
			if o.sequential {
				o.initErrors[id] = fmt.Errorf("initialization failed: %w", err)
				continue
			}
			// Activities remain in NotStarted state when initialization fails
			// (initialization failure is a structural issue, not individual activity failures)
			return fmt.Errorf("activity %s initialization failed: %w", id.String(), err)
		}
		activityLogger.Debug("activity initialized successfully")
	}

	// 3. Create completion channels for each activity
	for id := range o.activityMap {
		o.completionChans[id] = make(chan struct{}) // Unbuffered channel, closed when activity completes
		o.logger.Debug("created completion channel", "activity_id", id.String())
	}

	// 4. Start goroutines for each activity using map iteration
	var wg sync.WaitGroup
	errorChan := make(chan error, len(o.activityMap))

	for id, activity := range o.activityMap {
		wg.Add(1)
		o.logger.Debug("starting activity goroutine", "activity_id", id.String())
		go o.runActivity(ctx, id, activity, &wg, errorChan)
	}

	// 5. Wait for all activities to complete and collect all errors
	go func() {
		o.logger.Debug("waiting for all activities to complete")
		wg.Wait()
		o.logger.Debug("all activities completed, closing error channel")
		close(errorChan)
	}()

	// 6. Collect all errors before returning
	o.logger.Debug("collecting errors")
	var errs []error
	for err := range errorChan {
		if err != nil {
			o.logger.Error("activity execution error", "error", err)
			errs = append(errs, err)
		}
	}

	// Return the first error if any occurred, or all of them for a sequential run
	if len(errs) > 0 {
		o.logger.Error("execution completed with errors", "error_count", len(errs))
		if o.sequential {
			return errors.Join(errs...)
		}
		return errs[0]
	}

	o.logger.Info("execution completed successfully")
	return nil
}

// updateState records the activity's new result and notifies the registered
// state observer, if any. The map write is done under the lock; the observer is
// invoked afterwards outside the lock so implementations cannot deadlock against
// orchestrator methods.
func (o *Orchestrator) updateState(id ActivityID, result *Result) {
	o.mu.Lock()
	o.resultMap[id] = result
	o.mu.Unlock()

	if o.stateObserver != nil {
		o.stateObserver(id, result)
	}
}

// runActivity executes a single activity after waiting for its dependencies
func (o *Orchestrator) runActivity(ctx context.Context, id ActivityID, activity Activity, wg *sync.WaitGroup, errorChan chan<- error) {
	defer wg.Done()
	activityLogger := o.logger.With("activity_module", id.Module, "activity_type", id.Type, "activity_id", id.String())
	activityLogger.Debug("activity goroutine started")

	// Activity is now waiting for its dependencies to complete.
	o.updateState(id, &Result{State: Pending})

	// In a sequential run, wait for the previous activity to finish, successfully or not.
	if previous, ok := o.previous[id]; ok {
		<-o.completionChans[previous]
	}

	// Wait for all dependencies to complete successfully
	dependencies := o.dependencyMap[id]
	activityLogger.Debug("checking dependencies", "dependency_count", len(dependencies))

	for _, depID := range dependencies {
		activityLogger.Debug("waiting for dependency", "dependency", depID.String())

		// Wait for this specific dependency to complete
		select {
		case <-ctx.Done():
			activityLogger.Warn("activity cancelled due to context", "error", ctx.Err())
			// Update result to show cancellation (Error remains nil as per documentation)
			o.updateState(id, &Result{State: Skipped})
			// Signal completion for this activity since it's now skipped
			close(o.completionChans[id])
			errorChan <- fmt.Errorf("activity %s cancelled: %w", id.String(), ctx.Err())
			return
		case <-o.completionChans[depID]:
			// This dependency has completed, now check if it was successful
			activityLogger.Debug("dependency completed", "dependency", depID.String())
		}

		// Check if the dependency was successful using map lookup (O(1))
		o.mu.RLock()
		depResult, exists := o.resultMap[depID]
		o.mu.RUnlock()

		if !exists {
			activityLogger.Error("dependency completed but no result found", "dependency", depID.String())
			// Skipped activities have Error = nil as per documentation
			o.updateState(id, &Result{State: Skipped})
			// Signal completion for this activity since it's now skipped
			close(o.completionChans[id])
			errorChan <- fmt.Errorf("activity %s skipped: dependency %s completed but no result found", id.String(), depID.String())
			return
		}

		if !depResult.IsSuccess() {
			activityLogger.Error("dependency failed", "dependency", depID.String(), "error", depResult.Error)
			// Skipped activities have Error = nil as per documentation
			o.updateState(id, &Result{State: Skipped})
			// Signal completion for this activity since it's now skipped
			close(o.completionChans[id])
			errorChan <- fmt.Errorf("activity %s skipped due to dependency failure: %s", id.String(), depID.String())
			return
		}

		// This dependency succeeded, continue to check next dependency
		activityLogger.Debug("dependency succeeded", "dependency", depID.String())
	}

	activityLogger.Info("all dependencies satisfied, executing activity")

	// Mark as running
	result := &Result{State: Running, StartTime: time.Now()}
	o.updateState(id, result)

	// Execute the activity, unless it turned out to be misconfigured (sequential runs only)
	err := o.initErrors[id]
	if err == nil {
		err = activity.Execute(ctx)
	}
	endTime := time.Now()

	// Create final result (preserve StartTime from when we marked as Running)
	result = &Result{State: Completed, Error: err, StartTime: result.StartTime, EndTime: endTime}
	if err != nil {
		activityLogger.Error("activity execution failed", "error", err)
	} else {
		activityLogger.Info("activity execution completed successfully")
	}

	// Store final result
	o.updateState(id, result)

	// Signal completion
	close(o.completionChans[id])
	activityLogger.Debug("completion signal sent")

	// Report error if execution failed
	if err != nil {
		errorChan <- fmt.Errorf("activity %s failed: %w", id.String(), err)
	}
}

// buildDependencyGraph analyzes activity dependencies and injects config/dependencies
// Optimized to eliminate redundant activity ID calculations and use map operations
func (o *Orchestrator) buildDependencyGraph() error {
	o.logger.Debug("building dependency graph")

	// Create reverse lookup map: activity type -> ActivityID (for dependency resolution)
	activityTypeMap := make(map[reflect.Type]ActivityID, len(o.activityMap))

	// First pass: build activity type map and inject config
	// Use map iteration which is more efficient
	for id, activity := range o.activityMap {
		activityType := reflect.TypeOf(activity).Elem()
		activityTypeMap[activityType] = id

		o.logger.Debug("registered activity", "activity_id", id.String())

		// Inject config values (pass the already-computed ID)
		if err := o.injectFields(activity, id); err != nil {
			o.logger.Error("config injection failed", "activity_id", id.String(), "error", err)
			return fmt.Errorf("config injection failed for %s: %w", id.String(), err)
		}
	}

	// Second pass: build dependency graph and inject activity dependencies
	for id, activity := range o.activityMap {
		dependencies := []ActivityID{}

		activityValue := reflect.ValueOf(activity).Elem()
		activityType := activityValue.Type()

		for i := 0; i < activityType.NumField(); i++ {
			field := activityType.Field(i)
			fieldValue := activityValue.Field(i)

			// Only consider exported fields or blank identifier fields
			if field.PkgPath != "" && field.Name != "_" {
				o.logger.Debug("skipping unexported field", "activity_id", id.String(), "field_name", field.Name)
				continue
			}

			// Skip config fields
			if field.Tag.Get("config") != "" {
				continue
			}

			// Handle activity dependency injection (only if not already provided via factory)
			if field.Type.Kind() == reflect.Ptr {
				pointedType := field.Type.Elem()
				// Skip if this type was already provided via factory
				if _, hasFactory := o.factories[field.Type]; hasFactory {
					o.logger.Debug("skipping activity dependency - already provided via factory", "activity_id", id.String(), "field", field.Name)
					continue
				}
				if _, hasFactory := o.factories[pointedType]; hasFactory {
					o.logger.Debug("skipping activity dependency - pointed type already provided via factory", "activity_id", id.String(), "field", field.Name)
					continue
				}
				// Use map lookup for dependency resolution (O(1))
				if depID, exists := activityTypeMap[pointedType]; exists {
					// This is a dependency - record the dependency
					dependencies = append(dependencies, depID)
					o.logger.Debug("activity dependency detected", "activity_id", id.String(), "dependency", depID.String(), "field_name", field.Name)

					// Only inject the value if it's not an unnamed field (unnamed fields are for ordering only)
					if field.Name != "_" {
						// Use map lookup to get dependency activity (O(1))
						dependencyActivity := o.activityMap[depID]
						if fieldValue.CanSet() {
							fieldValue.Set(reflect.ValueOf(dependencyActivity))
							o.logger.Debug("dependency injected into named field", "activity_id", id.String(), "field", field.Name)
						} else {
							o.logger.Debug("dependency detected but field not settable", "activity_id", id.String(), "field", field.Name)
						}
					} else {
						o.logger.Debug("unnamed dependency registered for ordering only", "activity_id", id.String(), "dependency", depID.String())
					}
				} else if field.Name == "_" && field.Type.Implements(activityInterface) {
					// Ordering-only dependencies have no value that could be checked for nil
					// later, so without this the activity would run without its dependency.
					return fmt.Errorf("activity %s depends on %s, which was not added", id.String(), pointedType.String())
				} else {
					// Log when a potential dependency is not found
					o.logger.Debug("pointer field does not match any activity", "activity_id", id.String(), "field_name", field.Name, "pointed_type", pointedType.String())
				}
			} else if _, exists := activityTypeMap[field.Type]; exists {
				// Direct struct dependency - this is not allowed!
				return fmt.Errorf("activity %s dependency field %s must be a pointer (*%s), not a struct (%s)",
					id.String(), field.Name, field.Type.Name(), field.Type.Name())
			}
		}

		o.dependencyMap[id] = dependencies
	}

	// Log dependency graph
	o.logger.Debug("dependency graph built")
	for id, deps := range o.dependencyMap {
		depStrings := make([]string, len(deps))
		for i, dep := range deps {
			depStrings[i] = dep.String()
		}
		o.logger.Debug("dependency mapping", "activity_id", id.String(), "dependencies", depStrings)
	}

	// Validate no circular dependencies
	if err := o.validateNoCycles(); err != nil {
		o.logger.Error("circular dependency detected", "error", err)
		// For circular dependencies, leave results in NotStarted state with no individual errors
		// (circular dependency is a structural issue, not an individual activity failure)
		return fmt.Errorf("circular dependency detected: %w", err)
	}

	// Validate dependencies after injection
	if err := o.validateDependencies(); err != nil {
		// For validation failures, activities remain in NotStarted state with Error = nil
		// (dependency validation is a structural issue, not individual activity failures)
		return fmt.Errorf("dependency validation failed: %w", err)
	}

	return nil
}

// injectFields handles config and type injection for a single activity
// Optimized version that takes precomputed ActivityID to avoid redundant reflection
func (o *Orchestrator) injectFields(activity Activity, activityID ActivityID) error {
	activityValue := reflect.ValueOf(activity).Elem()
	activityType := activityValue.Type()

	for i := 0; i < activityType.NumField(); i++ {
		field := activityType.Field(i)
		fieldValue := activityValue.Field(i)

		// Only consider exported fields or blank identifier fields
		if field.PkgPath != "" && field.Name != "_" {
			o.logger.Debug("skipping unexported field", "activity_id", activityID.String(), "field_name", field.Name)
			continue
		}

		// Handle config injection
		if configTag := field.Tag.Get("config"); configTag != "" {
			o.logger.Debug("injecting config", "activity_id", activityID.String(), "field", field.Name, "config_path", configTag)
			if err := o.injectConfigValue(fieldValue, configTag); err != nil {
				return fmt.Errorf("config injection failed for field %s: %w", field.Name, err)
			}
			continue
		}

		// Handle non-activity type dependencies via factories
		if factoryEntry, hasFactory := o.factories[field.Type]; hasFactory {
			// Call factory to create instance for this activity
			instance := factoryEntry.fn(activityID)

			o.logger.Debug("injecting factory dependency",
				"activity_id", activityID.String(),
				"field", field.Name,
				"type", field.Type.String())

			// Allow nil values from factories
			if instance != nil {
				fieldValue.Set(reflect.ValueOf(instance))
			}
			continue
		}

		// If no factory registered, field remains uninitialized (zero value)
		// All dependencies must have a factory registered via Provide()
		// Factories can return nil for optional dependencies
	}

	return nil
}

// buildSequence links each activity to the one added before it. It returns an error if an
// activity was added before one it depends on, as the two would wait for each other.
func (o *Orchestrator) buildSequence() error {
	o.previous = make(map[ActivityID]ActivityID, len(o.order))
	o.initErrors = make(map[ActivityID]error)

	added := make(map[ActivityID]bool, len(o.order))
	for i, id := range o.order {
		for _, dep := range o.dependencyMap[id] {
			if !added[dep] {
				return fmt.Errorf("activity %s must be added after %s, which it depends on", id.String(), dep.String())
			}
		}
		added[id] = true
		if i > 0 {
			o.previous[id] = o.order[i-1]
		}
	}
	return nil
}

// validateNoCycles performs a topological sort to detect circular dependencies
// Uses optimized map operations but same algorithm
func (o *Orchestrator) validateNoCycles() error {
	// Use Kahn's algorithm for topological sorting
	inDegree := make(map[ActivityID]int, len(o.activityMap))

	// Initialize in-degree counts using map iteration
	for id := range o.activityMap {
		inDegree[id] = 0
	}

	// Calculate in-degrees: if A depends on B, then A has incoming edge from B
	for activityID, deps := range o.dependencyMap {
		inDegree[activityID] = len(deps) // Number of dependencies = in-degree
	}

	o.logger.Debug("calculated in-degrees")

	// Find activities with no incoming edges (no dependencies)
	queue := []ActivityID{}
	for id, degree := range inDegree {
		if degree == 0 {
			queue = append(queue, id)
			o.logger.Debug("activity has no dependencies", "activity_id", id.String())
		}
	}

	processed := 0
	for len(queue) > 0 {
		current := queue[0]
		queue = queue[1:]
		processed++
		o.logger.Debug("processing activity", "activity_id", current.String(), "processed", processed, "total", len(o.activityMap))

		// For each activity that depends on current, reduce its in-degree
		for activityID, deps := range o.dependencyMap {
			for _, dep := range deps {
				if dep.Equal(current) {
					inDegree[activityID]--
					if inDegree[activityID] == 0 {
						queue = append(queue, activityID)
						o.logger.Debug("activity dependencies satisfied", "activity_id", activityID.String())
					}
				}
			}
		}
	}

	if processed != len(o.activityMap) {
		return fmt.Errorf("circular dependency detected - only %d of %d activities could be processed", processed, len(o.activityMap))
	}

	o.logger.Debug("dependency validation completed", "processed", processed)
	return nil
}

// validateDependencies checks that all required dependencies are properly injected
// Uses map iteration for efficiency
func (o *Orchestrator) validateDependencies() error {
	for id, activity := range o.activityMap {
		activityLogger := o.logger.With("activity_id", id.String())
		activityLogger.Debug("validating activity dependencies")

		// Get activity type
		activityType := reflect.TypeOf(activity).Elem()
		activityValue := reflect.ValueOf(activity).Elem()

		// Check each field
		for i := 0; i < activityType.NumField(); i++ {
			field := activityType.Field(i)
			fieldValue := activityValue.Field(i)

			// Only consider exported fields or blank identifier fields
			if field.PkgPath != "" && field.Name != "_" {
				continue
			}

			// Skip non-pointer fields and fields with config tags
			if fieldValue.Kind() != reflect.Ptr || field.Tag.Get("config") != "" {
				continue
			}

			// Check if the field is nil (skip unnamed fields as they're used for ordering only)
			if fieldValue.IsNil() && field.Name != "_" {
				activityLogger.Error("nil dependency found", "field", field.Name, "type", field.Type.String())
				return fmt.Errorf("activity %s has nil dependency: %s (%s)", id.String(), field.Name, field.Type.String())
			}
		}
	}

	return nil
}

// injectConfigValue injects a config value using dot notation path
func (o *Orchestrator) injectConfigValue(fieldValue reflect.Value, configPath string) error {
	if o.config == nil {
		o.logger.Debug("no config provided, skipping config injection", "config_path", configPath)
		return nil
	}

	value := reflect.ValueOf(o.config)
	if value.Kind() == reflect.Ptr {
		value = value.Elem()
	}

	// Navigate through the config using dot notation
	parts := strings.Split(configPath, ".")
	for _, part := range parts {
		if value.Kind() != reflect.Struct {
			return fmt.Errorf("config path %s: expected struct, got %s", configPath, value.Kind())
		}

		// Try to find the field by name, handling common Go naming conventions
		var fieldVal reflect.Value

		// Try exact match first
		fieldVal = value.FieldByName(part)
		if !fieldVal.IsValid() {
			// Try capitalized version
			fieldName := strings.ToUpper(part[:1]) + part[1:]
			fieldVal = value.FieldByName(fieldName)
		}
		if !fieldVal.IsValid() {
			// Try all uppercase (for acronyms like API)
			fieldVal = value.FieldByName(strings.ToUpper(part))
		}

		// If still not found, try looking for YAML tags
		if !fieldVal.IsValid() {
			typ := value.Type()
			for i := 0; i < typ.NumField(); i++ {
				field := typ.Field(i)
				if yamlTag := field.Tag.Get("yaml"); yamlTag != "" {
					// Split the YAML tag to handle options like omitempty
					yamlName := strings.Split(yamlTag, ",")[0]
					if yamlName == part {
						fieldVal = value.Field(i)
						break
					}
				}
			}
		}

		if !fieldVal.IsValid() {
			return fmt.Errorf("config path %s: field for '%s' not found", configPath, part)
		}
		value = fieldVal
	}

	// Set the field value
	if !value.Type().AssignableTo(fieldValue.Type()) {
		return fmt.Errorf("config path %s: type %s not assignable to %s", configPath, value.Type(), fieldValue.Type())
	}

	fieldValue.Set(value)
	return nil
}

// GetAllResults returns a copy of all activity results (thread-safe).
//
// The returned map is a copy - modifications will not affect the orchestrator's internal state.
// Keys are ActivityID structs that uniquely identify activities across packages.
func (o *Orchestrator) GetAllResults() map[ActivityID]*Result {
	o.mu.RLock()
	defer o.mu.RUnlock()

	// Return a copy to prevent external modification
	results := make(map[ActivityID]*Result, len(o.resultMap))
	for id, result := range o.resultMap {
		results[id] = result
	}
	return results
}
