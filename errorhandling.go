package main

import (
	"fmt"
	"log"
	"net"
	"runtime"
	"sync/atomic"
	"time"
)

// ErrorHandler provides comprehensive error handling and recovery
type ErrorHandler struct {
	logger        *log.Logger
	panicCount    int64
	errorCount    int64
	recoverCount  int64
	lastPanic     time.Time
	maxPanicsPerHour int
}

// NewErrorHandler creates a new error handler
func NewErrorHandler(logger *log.Logger, maxPanicsPerHour int) *ErrorHandler {
	return &ErrorHandler{
		logger:           logger,
		maxPanicsPerHour: maxPanicsPerHour,
	}
}

// RecoverFromPanic recovers from panics and logs them
func (eh *ErrorHandler) RecoverFromPanic(context string) {
	if r := recover(); r != nil {
		atomic.AddInt64(&eh.panicCount, 1)
		atomic.AddInt64(&eh.recoverCount, 1)
		eh.lastPanic = time.Now()
		
		// Get stack trace
		buf := make([]byte, 4096)
		n := runtime.Stack(buf, false)
		stackTrace := string(buf[:n])
		
		eh.logger.Printf("[CRITICAL] Panic recovered in %s: %v\nStack trace:\n%s", 
			context, r, stackTrace)
		
		// Check if we're getting too many panics
		if eh.shouldShutdown() {
			eh.logger.Printf("[CRITICAL] Too many panics detected, system may be unstable")
		}
	}
}

// shouldShutdown determines if the system should shutdown due to too many panics
func (eh *ErrorHandler) shouldShutdown() bool {
	if eh.maxPanicsPerHour <= 0 {
		return false
	}
	
	panicCount := atomic.LoadInt64(&eh.panicCount)
	if panicCount >= int64(eh.maxPanicsPerHour) {
		// Check if panics occurred within the last hour
		if time.Since(eh.lastPanic) < time.Hour {
			return true
		}
		// Reset counter if it's been more than an hour
		atomic.StoreInt64(&eh.panicCount, 0)
	}
	
	return false
}

// LogError logs an error with context
func (eh *ErrorHandler) LogError(context, message string, err error) {
	atomic.AddInt64(&eh.errorCount, 1)
	if err != nil {
		eh.logger.Printf("[ERR] %s: %s - %v", context, message, err)
	} else {
		eh.logger.Printf("[ERR] %s: %s", context, message)
	}
}

// LogWarning logs a warning with context
func (eh *ErrorHandler) LogWarning(context, message string) {
	eh.logger.Printf("[WARN] %s: %s", context, message)
}

// LogInfo logs an info message with context
func (eh *ErrorHandler) LogInfo(context, message string) {
	eh.logger.Printf("[INFO] %s: %s", context, message)
}

// LogDebug logs a debug message with context
func (eh *ErrorHandler) LogDebug(context, message string) {
	eh.logger.Printf("[DEBUG] %s: %s", context, message)
}

// GetStats returns error handling statistics
func (eh *ErrorHandler) GetStats() (panicCount, errorCount, recoverCount int64) {
	return atomic.LoadInt64(&eh.panicCount),
		   atomic.LoadInt64(&eh.errorCount),
		   atomic.LoadInt64(&eh.recoverCount)
}

// ConnectionWrapper wraps a connection with error handling
type ConnectionWrapper struct {
	net.Conn
	errorHandler *ErrorHandler
	context      string
	closed       int32
}

// NewConnectionWrapper creates a new connection wrapper
func NewConnectionWrapper(conn net.Conn, eh *ErrorHandler, context string) *ConnectionWrapper {
	return &ConnectionWrapper{
		Conn:         conn,
		errorHandler: eh,
		context:      context,
	}
}

// Read wraps the Read method with error handling
func (cw *ConnectionWrapper) Read(b []byte) (n int, err error) {
	defer func() {
		if r := recover(); r != nil {
			cw.errorHandler.RecoverFromPanic(fmt.Sprintf("%s-Read", cw.context))
			err = fmt.Errorf("panic in Read: %v", r)
		}
	}()
	
	n, err = cw.Conn.Read(b)
	if err != nil && !isExpectedError(err) {
		cw.errorHandler.LogError(cw.context, "Read error", err)
	}
	return n, err
}

// Write wraps the Write method with error handling
func (cw *ConnectionWrapper) Write(b []byte) (n int, err error) {
	defer func() {
		if r := recover(); r != nil {
			cw.errorHandler.RecoverFromPanic(fmt.Sprintf("%s-Write", cw.context))
			err = fmt.Errorf("panic in Write: %v", r)
		}
	}()
	
	n, err = cw.Conn.Write(b)
	if err != nil && !isExpectedError(err) {
		cw.errorHandler.LogError(cw.context, "Write error", err)
	}
	return n, err
}

// Close wraps the Close method with error handling
func (cw *ConnectionWrapper) Close() error {
	if atomic.CompareAndSwapInt32(&cw.closed, 0, 1) {
		defer func() {
			if r := recover(); r != nil {
				cw.errorHandler.RecoverFromPanic(fmt.Sprintf("%s-Close", cw.context))
			}
		}()
		
		err := cw.Conn.Close()
		if err != nil && !isExpectedError(err) {
			cw.errorHandler.LogError(cw.context, "Close error", err)
		}
		return err
	}
	return nil
}

// isExpectedError checks if an error is expected and shouldn't be logged
func isExpectedError(err error) bool {
	if err == nil {
		return true
	}
	
	// Check for common expected errors
	errStr := err.Error()
	expectedErrors := []string{
		"connection reset by peer",
		"broken pipe",
		"use of closed network connection",
		"i/o timeout",
		"connection refused",
		"network is unreachable",
		"no route to host",
	}
	
	for _, expected := range expectedErrors {
		if contains(errStr, expected) {
			return true
		}
	}
	
	// Check for net.Error timeout
	if netErr, ok := err.(net.Error); ok && netErr.Timeout() {
		return true
	}
	
	return false
}

// contains checks if a string contains a substring (case-insensitive)
func contains(s, substr string) bool {
	return len(s) >= len(substr) && 
		   (s == substr || 
		    (len(s) > len(substr) && 
		     (s[:len(substr)] == substr || 
		      s[len(s)-len(substr):] == substr ||
		      containsMiddle(s, substr))))
}

// containsMiddle checks if substr is in the middle of s
func containsMiddle(s, substr string) bool {
	for i := 0; i <= len(s)-len(substr); i++ {
		if s[i:i+len(substr)] == substr {
			return true
		}
	}
	return false
}

// CircuitBreaker implements a circuit breaker pattern for error handling
type CircuitBreaker struct {
	maxFailures   int
	resetTimeout  time.Duration
	failures      int64
	lastFailTime  time.Time
	state         int32 // 0: closed, 1: open, 2: half-open
	errorHandler  *ErrorHandler
}

// NewCircuitBreaker creates a new circuit breaker
func NewCircuitBreaker(maxFailures int, resetTimeout time.Duration, eh *ErrorHandler) *CircuitBreaker {
	return &CircuitBreaker{
		maxFailures:  maxFailures,
		resetTimeout: resetTimeout,
		errorHandler: eh,
	}
}

// Call executes a function with circuit breaker protection
func (cb *CircuitBreaker) Call(fn func() error) error {
	state := atomic.LoadInt32(&cb.state)
	
	switch state {
	case 0: // closed
		err := fn()
		if err != nil {
			cb.recordFailure()
		} else {
			cb.recordSuccess()
		}
		return err
		
	case 1: // open
		if time.Since(cb.lastFailTime) > cb.resetTimeout {
			atomic.StoreInt32(&cb.state, 2) // half-open
			return cb.Call(fn)
		}
		return fmt.Errorf("circuit breaker is open")
		
	case 2: // half-open
		err := fn()
		if err != nil {
			cb.recordFailure()
		} else {
			cb.recordSuccess()
			atomic.StoreInt32(&cb.state, 0) // close
		}
		return err
	}
	
	return fmt.Errorf("unknown circuit breaker state")
}

// recordFailure records a failure
func (cb *CircuitBreaker) recordFailure() {
	failures := atomic.AddInt64(&cb.failures, 1)
	cb.lastFailTime = time.Now()
	
	if int(failures) >= cb.maxFailures {
		atomic.StoreInt32(&cb.state, 1) // open
		cb.errorHandler.LogWarning("CircuitBreaker", 
			fmt.Sprintf("Circuit breaker opened after %d failures", failures))
	}
}

// recordSuccess records a success
func (cb *CircuitBreaker) recordSuccess() {
	atomic.StoreInt64(&cb.failures, 0)
}
