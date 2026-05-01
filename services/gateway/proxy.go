package main

import (
	"log"
	"net"
	"sync"
)

type portProxy struct {
	port    int
	podAddr *net.UDPAddr
	conn    *net.UDPConn
	clients map[string]*net.UDPConn
	mu      sync.Mutex
	stopCh  chan struct{}
}

func newPortProxy(port int, podAddr *net.UDPAddr) (*portProxy, error) {
	conn, err := net.ListenUDP("udp", &net.UDPAddr{Port: port})
	if err != nil {
		return nil, err
	}
	return &portProxy{
		port:    port,
		podAddr: podAddr,
		conn:    conn,
		clients: make(map[string]*net.UDPConn),
		stopCh:  make(chan struct{}),
	}, nil
}

func (p *portProxy) run() {
	buf := make([]byte, 65536)
	for {
		n, clientAddr, err := p.conn.ReadFromUDP(buf)
		if err != nil {
			select {
			case <-p.stopCh:
				return
			default:
				log.Printf("port %d: read error: %v", p.port, err)
				continue
			}
		}
		p.forward(buf[:n], clientAddr)
	}
}

func (p *portProxy) forward(data []byte, clientAddr *net.UDPAddr) {
	p.mu.Lock()
	upstream, ok := p.clients[clientAddr.String()]
	if !ok {
		var err error
		upstream, err = net.DialUDP("udp", nil, p.podAddr)
		if err != nil {
			p.mu.Unlock()
			log.Printf("port %d: dial pod error: %v", p.port, err)
			return
		}
		p.clients[clientAddr.String()] = upstream
		go p.readFromPod(upstream, clientAddr)
		log.Printf("port %d: new client %s -> %s (local: %s)", p.port, clientAddr, p.podAddr, upstream.LocalAddr())
	}
	p.mu.Unlock()

	n, err := upstream.Write(data)
	if err != nil {
		log.Printf("port %d: write to pod error: %v", p.port, err)
	} else {
		log.Printf("port %d: forwarded %d bytes to %s", p.port, n, p.podAddr)
	}
}

func (p *portProxy) readFromPod(upstream *net.UDPConn, clientAddr *net.UDPAddr) {
	buf := make([]byte, 65536)
	for {
		n, err := upstream.Read(buf)
		if err != nil {
			log.Printf("port %d: read from pod error: %v", p.port, err)
			return
		}
		log.Printf("port %d: received %d bytes from pod, forwarding to %s", p.port, n, clientAddr)
		if _, err := p.conn.WriteToUDP(buf[:n], clientAddr); err != nil {
			log.Printf("port %d: write to client error: %v", p.port, err)
		}
	}
}

func (p *portProxy) stop() {
	close(p.stopCh)
	p.conn.Close()
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, conn := range p.clients {
		conn.Close()
	}
}
