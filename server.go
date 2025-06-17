package main

import (
	"context"
	"fmt"
	"log"
	"net"
	"os"
	"os/signal"
	"strconv"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/armon/go-socks5"
	"github.com/caarlos0/env/v6"
)

type params struct {
	User                string        `env:"PROXY_USER" envDefault:""`
	Password            string        `env:"PROXY_PASSWORD" envDefault:""`
	Port                string        `env:"PROXY_PORT" envDefault:"1080"`
	AllowedDestFqdn     string        `env:"ALLOWED_DEST_FQDN" envDefault:""`
	AllowedIPs          []string      `env:"ALLOWED_IPS" envSeparator:"," envDefault:""`
	MaxConnections      int           `env:"MAX_CONNECTIONS" envDefault:"10000"`
	ConnectionTimeout   time.Duration `env:"CONNECTION_TIMEOUT" envDefault:"30s"`
	ReadTimeout         time.Duration `env:"READ_TIMEOUT" envDefault:"30s"`
	WriteTimeout        time.Duration `env:"WRITE_TIMEOUT" envDefault:"30s"`
	IdleTimeout         time.Duration `env:"IDLE_TIMEOUT" envDefault:"300s"`
	ShutdownTimeout     time.Duration `env:"SHUTDOWN_TIMEOUT" envDefault:"30s"`
	EnableMetrics       bool          `env:"ENABLE_METRICS" envDefault:"true"`
	MetricsPort         string        `env:"METRICS_PORT" envDefault:"8080"`
	LogLevel            string        `env:"LOG_LEVEL" envDefault:"INFO"`
	RateLimitPerSecond  int           `env:"RATE_LIMIT_PER_SECOND" envDefault:"10"`
	RateLimitBurst      int           `env:"RATE_LIMIT_BURST" envDefault:"20"`
	EnableConnectionPool bool         `env:"ENABLE_CONNECTION_POOL" envDefault:"true"`
	PoolMaxSize         int           `env:"POOL_MAX_SIZE" envDefault:"100"`
}

// StabilityServer wraps the SOCKS5 server with stability features
type StabilityServer struct {
	server          *socks5.Server
	listener        net.Listener
	config          *params
	activeConns     int64
	totalConns      int64
	rejectedConns   int64
	connMutex       sync.RWMutex
	connections     map[net.Conn]time.Time
	shutdown        chan struct{}
	shutdownOnce    sync.Once
	logger          *log.Logger
	rateLimiter     *RateLimiter
	connPool        *ConnectionPool
	startTime       time.Time
	errorHandler    *ErrorHandler
	circuitBreaker  *CircuitBreaker
}

// NewStabilityServer creates a new stability-enhanced SOCKS5 server
func NewStabilityServer(cfg *params) (*StabilityServer, error) {
	// Setup logger with appropriate level
	logger := log.New(os.Stdout, "", log.LstdFlags)

	// Initialize socks5 config with custom dialer for timeouts
	socks5conf := &socks5.Config{
		Logger: logger,
		Dial: func(ctx context.Context, network, addr string) (net.Conn, error) {
			dialer := &net.Dialer{
				Timeout:   cfg.ConnectionTimeout,
				KeepAlive: 30 * time.Second,
			}
			return dialer.DialContext(ctx, network, addr)
		},
	}

	if cfg.User+cfg.Password != "" {
		creds := socks5.StaticCredentials{
			cfg.User: cfg.Password,
		}
		cator := socks5.UserPassAuthenticator{Credentials: creds}
		socks5conf.AuthMethods = []socks5.Authenticator{cator}
	}

	// Configure rules for destination filtering and IP whitelisting
	var rules socks5.RuleSet

	if cfg.AllowedDestFqdn != "" && len(cfg.AllowedIPs) > 0 {
		// Both FQDN and IP filtering
		whitelist := make([]net.IP, len(cfg.AllowedIPs))
		for i, ip := range cfg.AllowedIPs {
			whitelist[i] = net.ParseIP(ip)
		}
		rules = &CombinedRuleSet{
			fqdnRule: PermitDestAddrPattern(cfg.AllowedDestFqdn),
			ipRule:   PermitSourceIPs(whitelist),
		}
	} else if cfg.AllowedDestFqdn != "" {
		rules = PermitDestAddrPattern(cfg.AllowedDestFqdn)
	} else if len(cfg.AllowedIPs) > 0 {
		whitelist := make([]net.IP, len(cfg.AllowedIPs))
		for i, ip := range cfg.AllowedIPs {
			whitelist[i] = net.ParseIP(ip)
		}
		rules = PermitSourceIPs(whitelist)
	}

	if rules != nil {
		socks5conf.Rules = rules
	}

	server, err := socks5.New(socks5conf)
	if err != nil {
		return nil, fmt.Errorf("failed to create SOCKS5 server: %v", err)
	}

	// Initialize rate limiter
	var rateLimiter *RateLimiter
	if cfg.RateLimitPerSecond > 0 {
		rateLimiter = NewRateLimiter(cfg.RateLimitPerSecond, cfg.RateLimitBurst, 5*time.Minute)
	}

	// Initialize connection pool
	var connPool *ConnectionPool
	if cfg.EnableConnectionPool {
		connPool = NewConnectionPool(cfg.PoolMaxSize, cfg.ConnectionTimeout)
	}

	// Initialize error handler
	errorHandler := NewErrorHandler(logger, 10) // Max 10 panics per hour

	// Initialize circuit breaker
	circuitBreaker := NewCircuitBreaker(5, 30*time.Second, errorHandler)

	return &StabilityServer{
		server:         server,
		config:         cfg,
		connections:    make(map[net.Conn]time.Time),
		shutdown:       make(chan struct{}),
		logger:         logger,
		rateLimiter:    rateLimiter,
		connPool:       connPool,
		startTime:      time.Now(),
		errorHandler:   errorHandler,
		circuitBreaker: circuitBreaker,
	}, nil
}

// trackConnection adds a connection to the tracking map
func (s *StabilityServer) trackConnection(conn net.Conn) {
	s.connMutex.Lock()
	defer s.connMutex.Unlock()

	s.connections[conn] = time.Now()
	atomic.AddInt64(&s.activeConns, 1)
	atomic.AddInt64(&s.totalConns, 1)
}

// untrackConnection removes a connection from the tracking map
func (s *StabilityServer) untrackConnection(conn net.Conn) {
	s.connMutex.Lock()
	defer s.connMutex.Unlock()

	delete(s.connections, conn)
	atomic.AddInt64(&s.activeConns, -1)
}

// getActiveConnections returns the current number of active connections
func (s *StabilityServer) getActiveConnections() int64 {
	return atomic.LoadInt64(&s.activeConns)
}

// getTotalConnections returns the total number of connections handled
func (s *StabilityServer) getTotalConnections() int64 {
	return atomic.LoadInt64(&s.totalConns)
}

// enhancedServeConn wraps the original ServeConn with stability features
func (s *StabilityServer) enhancedServeConn(conn net.Conn) {
	defer func() {
		s.errorHandler.RecoverFromPanic("enhancedServeConn")
		s.untrackConnection(conn)
		conn.Close()
	}()

	// Extract client IP for rate limiting
	var clientIP net.IP
	if tcpAddr, ok := conn.RemoteAddr().(*net.TCPAddr); ok {
		clientIP = tcpAddr.IP
	}

	// Check rate limiting
	if s.rateLimiter != nil && clientIP != nil {
		if !s.rateLimiter.Allow(clientIP) {
			atomic.AddInt64(&s.rejectedConns, 1)
			s.errorHandler.LogWarning("RateLimit", fmt.Sprintf("Rate limit exceeded for %s", clientIP))
			return
		}
	}

	// Check connection limits
	if s.getActiveConnections() >= int64(s.config.MaxConnections) {
		atomic.AddInt64(&s.rejectedConns, 1)
		s.errorHandler.LogWarning("ConnectionLimit",
			fmt.Sprintf("Connection limit reached (%d), rejecting connection from %s",
				s.config.MaxConnections, conn.RemoteAddr()))
		return
	}

	// Track this connection
	s.trackConnection(conn)

	// Set connection timeouts
	if tcpConn, ok := conn.(*net.TCPConn); ok {
		tcpConn.SetKeepAlive(true)
		tcpConn.SetKeepAlivePeriod(30 * time.Second)
	}

	// Set read/write timeouts
	conn.SetReadDeadline(time.Now().Add(s.config.ReadTimeout))
	conn.SetWriteDeadline(time.Now().Add(s.config.WriteTimeout))

	// Wrap connection with error handling
	wrappedConn := NewConnectionWrapper(conn, s.errorHandler,
		fmt.Sprintf("Client-%s", conn.RemoteAddr()))

	// Handle the connection with circuit breaker protection
	err := s.circuitBreaker.Call(func() error {
		return s.server.ServeConn(wrappedConn)
	})

	if err != nil && !isExpectedError(err) {
		s.errorHandler.LogError("ServeConn",
			fmt.Sprintf("Connection from %s error", conn.RemoteAddr()), err)
	}
}

// ListenAndServe starts the server with stability enhancements
func (s *StabilityServer) ListenAndServe() error {
	listener, err := net.Listen("tcp", ":"+s.config.Port)
	if err != nil {
		return fmt.Errorf("failed to listen on port %s: %v", s.config.Port, err)
	}
	s.listener = listener

	s.logger.Printf("[INFO] SOCKS5 proxy server starting on port %s", s.config.Port)
	s.logger.Printf("[INFO] Max connections: %d", s.config.MaxConnections)
	s.logger.Printf("[INFO] Connection timeout: %v", s.config.ConnectionTimeout)
	s.logger.Printf("[INFO] Read timeout: %v", s.config.ReadTimeout)
	s.logger.Printf("[INFO] Write timeout: %v", s.config.WriteTimeout)

	// Start metrics server if enabled
	if s.config.EnableMetrics {
		go s.startMetricsServer()
	}

	// Start connection cleanup routine
	go s.connectionCleanup()

	// Accept connections
	for {
		select {
		case <-s.shutdown:
			s.logger.Printf("[INFO] Server shutdown requested")
			return nil
		default:
			conn, err := listener.Accept()
			if err != nil {
				select {
				case <-s.shutdown:
					return nil
				default:
					s.logger.Printf("[ERR] Failed to accept connection: %v", err)
					continue
				}
			}

			go s.enhancedServeConn(conn)
		}
	}
}

// connectionCleanup periodically cleans up idle connections
func (s *StabilityServer) connectionCleanup() {
	ticker := time.NewTicker(60 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-s.shutdown:
			return
		case <-ticker.C:
			s.cleanupIdleConnections()
		}
	}
}

// cleanupIdleConnections closes connections that have been idle too long
func (s *StabilityServer) cleanupIdleConnections() {
	s.connMutex.Lock()
	defer s.connMutex.Unlock()

	now := time.Now()
	var toClose []net.Conn

	for conn, startTime := range s.connections {
		if now.Sub(startTime) > s.config.IdleTimeout {
			toClose = append(toClose, conn)
		}
	}

	for _, conn := range toClose {
		s.logger.Printf("[DEBUG] Closing idle connection from %s", conn.RemoteAddr())
		delete(s.connections, conn)
		conn.Close()
		atomic.AddInt64(&s.activeConns, -1)
	}

	if len(toClose) > 0 {
		s.logger.Printf("[INFO] Cleaned up %d idle connections", len(toClose))
	}
}

// startMetricsServer starts a simple HTTP server for metrics
func (s *StabilityServer) startMetricsServer() {
	http := &net.TCPAddr{Port: parsePort(s.config.MetricsPort)}
	listener, err := net.ListenTCP("tcp", http)
	if err != nil {
		s.logger.Printf("[ERR] Failed to start metrics server: %v", err)
		return
	}
	defer listener.Close()

	s.logger.Printf("[INFO] Metrics server started on port %s", s.config.MetricsPort)

	for {
		select {
		case <-s.shutdown:
			return
		default:
			conn, err := listener.Accept()
			if err != nil {
				continue
			}
			go s.handleMetricsRequest(conn)
		}
	}
}

// handleMetricsRequest handles HTTP requests for metrics
func (s *StabilityServer) handleMetricsRequest(conn net.Conn) {
	defer conn.Close()

	// Simple HTTP response with metrics
	uptime := time.Since(s.startTime).Seconds()
	panicCount, errorCount, recoverCount := s.errorHandler.GetStats()

	response := fmt.Sprintf(`HTTP/1.1 200 OK
Content-Type: text/plain
Connection: close

# SOCKS5 Proxy Metrics
active_connections %d
total_connections %d
rejected_connections %d
max_connections %d
uptime_seconds %.0f
rate_limit_enabled %t
connection_pool_enabled %t
panic_count %d
error_count %d
recover_count %d
`,
		s.getActiveConnections(),
		s.getTotalConnections(),
		atomic.LoadInt64(&s.rejectedConns),
		s.config.MaxConnections,
		uptime,
		s.rateLimiter != nil,
		s.connPool != nil,
		panicCount,
		errorCount,
		recoverCount,
	)

	conn.Write([]byte(response))
}

// parsePort safely parses a port string to int
func parsePort(portStr string) int {
	port, err := strconv.Atoi(portStr)
	if err != nil {
		return 8080 // default
	}
	return port
}

// Shutdown gracefully shuts down the server
func (s *StabilityServer) Shutdown(ctx context.Context) error {
	s.shutdownOnce.Do(func() {
		close(s.shutdown)

		if s.listener != nil {
			s.listener.Close()
		}

		// Wait for connections to close or timeout
		done := make(chan struct{})
		go func() {
			defer close(done)
			for {
				if s.getActiveConnections() == 0 {
					return
				}
				time.Sleep(100 * time.Millisecond)
			}
		}()

		select {
		case <-done:
			s.logger.Printf("[INFO] All connections closed gracefully")
		case <-ctx.Done():
			s.logger.Printf("[WARN] Shutdown timeout reached, forcing close")
			s.forceCloseConnections()
		}
	})
	return nil
}

// forceCloseConnections forcefully closes all active connections
func (s *StabilityServer) forceCloseConnections() {
	s.connMutex.Lock()
	defer s.connMutex.Unlock()

	for conn := range s.connections {
		conn.Close()
	}
	s.connections = make(map[net.Conn]time.Time)
	atomic.StoreInt64(&s.activeConns, 0)
}

func main() {
	// Parse configuration
	cfg := params{}
	if err := env.Parse(&cfg); err != nil {
		log.Fatalf("Failed to parse configuration: %v", err)
	}

	// Create stability-enhanced server
	server, err := NewStabilityServer(&cfg)
	if err != nil {
		log.Fatalf("Failed to create server: %v", err)
	}

	// Setup signal handling for graceful shutdown
	sigChan := make(chan os.Signal, 1)
	signal.Notify(sigChan, syscall.SIGINT, syscall.SIGTERM)

	// Start server in a goroutine
	serverErr := make(chan error, 1)
	go func() {
		serverErr <- server.ListenAndServe()
	}()

	// Wait for shutdown signal or server error
	select {
	case sig := <-sigChan:
		log.Printf("[INFO] Received signal %v, initiating graceful shutdown", sig)

		// Create shutdown context with timeout
		ctx, cancel := context.WithTimeout(context.Background(), cfg.ShutdownTimeout)
		defer cancel()

		// Shutdown server gracefully
		if err := server.Shutdown(ctx); err != nil {
			log.Printf("[ERR] Error during shutdown: %v", err)
		}

		log.Printf("[INFO] Server shutdown complete")

	case err := <-serverErr:
		if err != nil {
			log.Fatalf("[ERR] Server error: %v", err)
		}
	}
}
