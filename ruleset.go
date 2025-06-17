package main

import (
	"net"
	"regexp"

	"github.com/armon/go-socks5"
	"golang.org/x/net/context"
)

// PermitDestAddrPattern returns a RuleSet which selectively allows addresses
func PermitDestAddrPattern(pattern string) socks5.RuleSet {
	return &PermitDestAddrPatternRuleSet{pattern}
}

// PermitDestAddrPatternRuleSet is an implementation of the RuleSet which
// enables filtering supported destination address
type PermitDestAddrPatternRuleSet struct {
	AllowedFqdnPattern string
}

func (p *PermitDestAddrPatternRuleSet) Allow(ctx context.Context, req *socks5.Request) (context.Context, bool) {
	match, _ := regexp.MatchString(p.AllowedFqdnPattern, req.DestAddr.FQDN)
	return ctx, match
}

// PermitSourceIPs returns a RuleSet which allows connections from specific source IPs
func PermitSourceIPs(allowedIPs []net.IP) socks5.RuleSet {
	return &PermitSourceIPsRuleSet{allowedIPs}
}

// PermitSourceIPsRuleSet is an implementation of the RuleSet which
// enables filtering based on source IP addresses
type PermitSourceIPsRuleSet struct {
	AllowedIPs []net.IP
}

func (p *PermitSourceIPsRuleSet) Allow(ctx context.Context, req *socks5.Request) (context.Context, bool) {
	if len(p.AllowedIPs) == 0 {
		return ctx, true
	}
	
	// Get the source IP from the request
	if req.RemoteAddr != nil && req.RemoteAddr.IP != nil {
		sourceIP := req.RemoteAddr.IP
		for _, allowedIP := range p.AllowedIPs {
			if sourceIP.Equal(allowedIP) {
				return ctx, true
			}
		}
	}
	
	return ctx, false
}

// CombinedRuleSet combines multiple rules and requires all to pass
type CombinedRuleSet struct {
	fqdnRule socks5.RuleSet
	ipRule   socks5.RuleSet
}

func (c *CombinedRuleSet) Allow(ctx context.Context, req *socks5.Request) (context.Context, bool) {
	// Both rules must allow the request
	ctx, allowed1 := c.fqdnRule.Allow(ctx, req)
	if !allowed1 {
		return ctx, false
	}
	
	ctx, allowed2 := c.ipRule.Allow(ctx, req)
	return ctx, allowed2
}
