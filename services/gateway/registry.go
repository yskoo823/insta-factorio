package main

import (
	"fmt"
	"log"
	"net"
	"sync"
)

type registry struct {
	mu      sync.Mutex
	proxies map[int]*portProxy
	minPort int
	maxPort int
}

func newRegistry(minPort, maxPort int) *registry {
	return &registry{
		proxies: make(map[int]*portProxy),
		minPort: minPort,
		maxPort: maxPort,
	}
}

func (r *registry) allocate(podIP string, podPort int) (int, error) {
	podAddr, err := net.ResolveUDPAddr("udp", fmt.Sprintf("%s:%d", podIP, podPort))
	if err != nil {
		return 0, fmt.Errorf("invalid pod address: %w", err)
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	for port := r.minPort; port <= r.maxPort; port++ {
		if _, ok := r.proxies[port]; ok {
			continue
		}
		proxy, err := newPortProxy(port, podAddr)
		if err != nil {
			return 0, fmt.Errorf("failed to open port %d: %w", port, err)
		}
		r.proxies[port] = proxy
		go proxy.run()
		log.Printf("allocated port %d -> %s:%d", port, podIP, podPort)
		return port, nil
	}

	return 0, fmt.Errorf("no ports available in range %d-%d", r.minPort, r.maxPort)
}

func (r *registry) release(port int) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	proxy, ok := r.proxies[port]
	if !ok {
		return fmt.Errorf("port %d is not allocated", port)
	}
	proxy.stop()
	delete(r.proxies, port)
	log.Printf("released port %d", port)
	return nil
}
