package main

import (
	"net"
	"sync"
	"time"
)

// RateLimiter implements a token bucket rate limiter per IP
type RateLimiter struct {
	buckets map[string]*TokenBucket
	mutex   sync.RWMutex
	rate    int           // tokens per second
	burst   int           // bucket size
	cleanup time.Duration // cleanup interval
}

// TokenBucket represents a token bucket for rate limiting
type TokenBucket struct {
	tokens    int
	lastRefill time.Time
	rate      int
	burst     int
	mutex     sync.Mutex
}

// NewRateLimiter creates a new rate limiter
func NewRateLimiter(rate, burst int, cleanup time.Duration) *RateLimiter {
	rl := &RateLimiter{
		buckets: make(map[string]*TokenBucket),
		rate:    rate,
		burst:   burst,
		cleanup: cleanup,
	}
	
	// Start cleanup routine
	go rl.cleanupRoutine()
	
	return rl
}

// Allow checks if a request from the given IP is allowed
func (rl *RateLimiter) Allow(ip net.IP) bool {
	ipStr := ip.String()
	
	rl.mutex.RLock()
	bucket, exists := rl.buckets[ipStr]
	rl.mutex.RUnlock()
	
	if !exists {
		rl.mutex.Lock()
		// Double-check after acquiring write lock
		if bucket, exists = rl.buckets[ipStr]; !exists {
			bucket = &TokenBucket{
				tokens:     rl.burst,
				lastRefill: time.Now(),
				rate:       rl.rate,
				burst:      rl.burst,
			}
			rl.buckets[ipStr] = bucket
		}
		rl.mutex.Unlock()
	}
	
	return bucket.consume()
}

// consume attempts to consume a token from the bucket
func (tb *TokenBucket) consume() bool {
	tb.mutex.Lock()
	defer tb.mutex.Unlock()
	
	now := time.Now()
	elapsed := now.Sub(tb.lastRefill)
	
	// Refill tokens based on elapsed time
	tokensToAdd := int(elapsed.Seconds()) * tb.rate
	if tokensToAdd > 0 {
		tb.tokens += tokensToAdd
		if tb.tokens > tb.burst {
			tb.tokens = tb.burst
		}
		tb.lastRefill = now
	}
	
	// Try to consume a token
	if tb.tokens > 0 {
		tb.tokens--
		return true
	}
	
	return false
}

// cleanupRoutine periodically removes old buckets
func (rl *RateLimiter) cleanupRoutine() {
	ticker := time.NewTicker(rl.cleanup)
	defer ticker.Stop()
	
	for range ticker.C {
		rl.cleanup()
	}
}

// cleanup removes buckets that haven't been used recently
func (rl *RateLimiter) cleanup() {
	rl.mutex.Lock()
	defer rl.mutex.Unlock()
	
	now := time.Now()
	cutoff := now.Add(-rl.cleanup * 2) // Remove buckets older than 2x cleanup interval
	
	for ip, bucket := range rl.buckets {
		bucket.mutex.Lock()
		if bucket.lastRefill.Before(cutoff) {
			delete(rl.buckets, ip)
		}
		bucket.mutex.Unlock()
	}
}

// ConnectionPool manages a pool of outbound connections
type ConnectionPool struct {
	pools   map[string]*HostPool
	mutex   sync.RWMutex
	maxSize int
	timeout time.Duration
}

// HostPool represents a connection pool for a specific host
type HostPool struct {
	connections chan net.Conn
	host        string
	maxSize     int
	timeout     time.Duration
	mutex       sync.Mutex
}

// NewConnectionPool creates a new connection pool
func NewConnectionPool(maxSize int, timeout time.Duration) *ConnectionPool {
	return &ConnectionPool{
		pools:   make(map[string]*HostPool),
		maxSize: maxSize,
		timeout: timeout,
	}
}

// Get retrieves a connection from the pool or creates a new one
func (cp *ConnectionPool) Get(host string) (net.Conn, error) {
	cp.mutex.RLock()
	pool, exists := cp.pools[host]
	cp.mutex.RUnlock()
	
	if !exists {
		cp.mutex.Lock()
		// Double-check after acquiring write lock
		if pool, exists = cp.pools[host]; !exists {
			pool = &HostPool{
				connections: make(chan net.Conn, cp.maxSize),
				host:        host,
				maxSize:     cp.maxSize,
				timeout:     cp.timeout,
			}
			cp.pools[host] = pool
		}
		cp.mutex.Unlock()
	}
	
	return pool.getConnection()
}

// Put returns a connection to the pool
func (cp *ConnectionPool) Put(host string, conn net.Conn) {
	cp.mutex.RLock()
	pool, exists := cp.pools[host]
	cp.mutex.RUnlock()
	
	if exists {
		pool.putConnection(conn)
	} else {
		conn.Close()
	}
}

// getConnection gets a connection from the host pool
func (hp *HostPool) getConnection() (net.Conn, error) {
	select {
	case conn := <-hp.connections:
		// Test if connection is still valid
		if isConnValid(conn) {
			return conn, nil
		}
		conn.Close()
		fallthrough
	default:
		// Create new connection
		dialer := &net.Dialer{
			Timeout:   hp.timeout,
			KeepAlive: 30 * time.Second,
		}
		return dialer.Dial("tcp", hp.host)
	}
}

// putConnection returns a connection to the host pool
func (hp *HostPool) putConnection(conn net.Conn) {
	if !isConnValid(conn) {
		conn.Close()
		return
	}
	
	select {
	case hp.connections <- conn:
		// Successfully returned to pool
	default:
		// Pool is full, close the connection
		conn.Close()
	}
}

// isConnValid checks if a connection is still valid
func isConnValid(conn net.Conn) bool {
	if conn == nil {
		return false
	}
	
	// Set a very short deadline to test the connection
	conn.SetReadDeadline(time.Now().Add(1 * time.Millisecond))
	defer conn.SetReadDeadline(time.Time{})
	
	// Try to read one byte
	one := make([]byte, 1)
	_, err := conn.Read(one)
	
	// If we get a timeout, the connection is likely still valid
	if netErr, ok := err.(net.Error); ok && netErr.Timeout() {
		return true
	}
	
	// Any other error means the connection is not valid
	return false
}
