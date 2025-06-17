# go-socks5-proxy

Simple socks5 server using go-socks5 with authentication, allowed ips list and destination FQDNs filtering

# Examples

- Run docker container using default container port 1080 and expose it to world using host port 1080, with auth creds

    ```docker run -d --name socks5 -p 1080:1080 -e PROXY_USER=<PROXY_USER> -e PROXY_PASSWORD=<PROXY_PASSWORD>  serjs/go-socks5-proxy```

    - Leave `PROXY_USER` and `PROXY_PASSWORD` empty for skip authentication options while running socks5 server, see example below

- Run docker container using specifit container port and expose it to host port 1090, without auth creds

    ```docker run -d --name socks5 -p 1090:9090 -e PROXY_PORT=9090 serjs/go-socks5-proxy```

# List of supported config parameters

|ENV variable|Type|Default|Description|
|------------|----|-------|-----------|
|PROXY_USER|String|EMPTY|Set proxy user (also required existed PROXY_PASS)|
|PROXY_PASSWORD|String|EMPTY|Set proxy password for auth, used with PROXY_USER|
|PROXY_PORT|String|1080|Set listen port for application inside docker container|
|ALLOWED_DEST_FQDN|String|EMPTY|Allowed destination address regular expression pattern. Default allows all.|
|ALLOWED_IPS|String|Empty|Set allowed IP's that can connect to proxy, separator `,`|
|MAX_CONNECTIONS|Integer|10000|Maximum number of concurrent connections|
|CONNECTION_TIMEOUT|Duration|30s|Timeout for establishing outbound connections|
|READ_TIMEOUT|Duration|30s|Timeout for reading from connections|
|WRITE_TIMEOUT|Duration|30s|Timeout for writing to connections|
|IDLE_TIMEOUT|Duration|300s|Timeout for idle connections before cleanup|
|SHUTDOWN_TIMEOUT|Duration|30s|Timeout for graceful shutdown|
|ENABLE_METRICS|Boolean|true|Enable metrics HTTP server|
|METRICS_PORT|String|8080|Port for metrics HTTP server|
|LOG_LEVEL|String|INFO|Logging level (DEBUG, INFO, WARN, ERR)|
|RATE_LIMIT_PER_SECOND|Integer|10|Rate limit per IP per second (0 to disable)|
|RATE_LIMIT_BURST|Integer|20|Rate limit burst size per IP|
|ENABLE_CONNECTION_POOL|Boolean|true|Enable connection pooling for outbound connections|
|POOL_MAX_SIZE|Integer|100|Maximum connections per destination host in pool|


# Build your own image:
`docker-compose -f docker-compose.build.yml up -d`\
Just don't forget to set parameters in the `.env` file.

# Performance & Capacity

## Server Architecture
- **Language**: Go (highly efficient for concurrent connections)
- **Concurrency**: Goroutine-based, each connection handled in separate goroutine
- **Container**: Distroless base image (~2-5MB overhead)
- **Memory per connection**: ~20-75KB (including TCP buffers and goroutine stack)

## Capacity Estimates

### Resource Requirements (4GB RAM + 1 CPU Container)

| **Usage Scenario** | **Concurrent Users** | **Notes** |
|-------------------|---------------------|-----------|
| **Light browsing** | 15,000 - 25,000 | Short-lived connections, low bandwidth |
| **Streaming/Downloads** | 5,000 - 10,000 | Long-lived connections, high bandwidth |
| **Mixed usage** | 10,000 - 15,000 | Typical real-world scenario |
| **Peak burst capacity** | 40,000 - 50,000 | Theoretical maximum with optimizations |

### Memory Usage
- **Goroutine stack**: ~2-8KB per connection
- **TCP buffers**: ~16-64KB per connection
- **Application overhead**: ~1-2KB per connection
- **Total per active connection**: ~20-75KB average

## Performance Optimization

### System Limits
```bash
# Increase file descriptor limits
ulimit -n 100000

# Optimize TCP settings for high concurrency
echo 'net.core.somaxconn = 65536' >> /etc/sysctl.conf
echo 'net.ipv4.tcp_max_syn_backlog = 65536' >> /etc/sysctl.conf
```

### Docker Run with Optimizations
```bash
docker run -d --name socks5 \
  --ulimit nofile=100000:100000 \
  --sysctl net.core.somaxconn=65536 \
  -p 1080:1080 \
  -e PROXY_USER=<PROXY_USER> \
  -e PROXY_PASSWORD=<PROXY_PASSWORD> \
  serjs/go-socks5-proxy
```

### Bottlenecks to Consider
1. **Network I/O**: Single CPU may become bottleneck for high-bandwidth users
2. **File descriptors**: Default Linux limit ~65,536 (increase with ulimit)
3. **Kernel TCP buffers**: May need tuning for high concurrency
4. **Container limits**: Docker default ulimits may restrict connections

# Stability Features

## Enhanced Connection Management
- **Connection Limits**: Configurable maximum concurrent connections
- **Connection Timeouts**: Read, write, and idle timeouts to prevent resource leaks
- **Connection Pooling**: Reuse outbound connections to reduce overhead
- **Graceful Shutdown**: Proper signal handling with connection draining

## Rate Limiting & Abuse Prevention
- **Per-IP Rate Limiting**: Token bucket algorithm with configurable rates
- **Burst Control**: Allow temporary bursts while maintaining overall limits
- **Automatic Cleanup**: Periodic cleanup of rate limiting buckets

## Error Handling & Recovery
- **Panic Recovery**: Comprehensive panic recovery with stack traces
- **Circuit Breaker**: Automatic failure detection and recovery
- **Error Classification**: Distinguish between expected and unexpected errors
- **Connection Wrapping**: Safe connection handling with error recovery

## Monitoring & Metrics
- **Built-in Metrics Server**: HTTP endpoint for monitoring (default port 8080)
- **Connection Statistics**: Active, total, and rejected connection counts
- **Error Statistics**: Panic, error, and recovery counts
- **Performance Metrics**: Uptime, rate limiting status, pool status

### Available Metrics
Access metrics at `http://localhost:8080` (or configured METRICS_PORT):
```
active_connections 150
total_connections 5420
rejected_connections 23
max_connections 10000
uptime_seconds 3600
rate_limit_enabled true
connection_pool_enabled true
panic_count 0
error_count 12
recover_count 0
```

## Production Configuration Example
```bash
docker run -d --name socks5-production \
  --ulimit nofile=100000:100000 \
  --sysctl net.core.somaxconn=65536 \
  -p 1080:1080 \
  -p 8080:8080 \
  -e PROXY_USER=myuser \
  -e PROXY_PASSWORD=mypassword \
  -e MAX_CONNECTIONS=15000 \
  -e CONNECTION_TIMEOUT=30s \
  -e READ_TIMEOUT=30s \
  -e WRITE_TIMEOUT=30s \
  -e IDLE_TIMEOUT=300s \
  -e RATE_LIMIT_PER_SECOND=20 \
  -e RATE_LIMIT_BURST=50 \
  -e ENABLE_CONNECTION_POOL=true \
  -e POOL_MAX_SIZE=200 \
  -e ENABLE_METRICS=true \
  -e METRICS_PORT=8080 \
  -e LOG_LEVEL=INFO \
  serjs/go-socks5-proxy
```

# Test running service

Assuming that you are using container on 1080 host docker port

## Without authentication

```curl --socks5 <docker host ip>:1080  https://ifcfg.co``` - result must show docker host ip (for bridged network)

or

```docker run --rm curlimages/curl:7.65.3 -s --socks5 <docker host ip>:1080 https://ifcfg.co```

## With authentication

```curl --socks5 <docker host ip>:1080 -U <PROXY_USER>:<PROXY_PASSWORD> http://ifcfg.co```

or

```docker run --rm curlimages/curl:7.65.3 -s --socks5 <PROXY_USER>:<PROXY_PASSWORD>@<docker host ip>:1080 http://ifcfg.co```

# Authors

* **Sergey Bogayrets**

See also the list of [contributors](https://github.com/serjs/socks5-server/graphs/contributors) who participated in this project.
