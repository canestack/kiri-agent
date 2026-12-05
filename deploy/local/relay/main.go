// Command relay is a dev-network helper for the spike, not part of the agent: a plain TCP pass-through from the
// test Mac to the dev Mac's Kiri Cloud edge. macOS's Local Network privacy setting stops OrbStack's VM (and so
// the k3s pods) from reaching other machines on the LAN, while processes started over ssh may. TLS is not
// touched: the agent still checks the edge's certificate against the dev CA end to end.
//
// Usage: relay -listen 127.0.0.1:18473 -to 192.168.2.89:8473
package main

import (
	"flag"
	"io"
	"log"
	"net"
	"time"
)

func main() {
	listen := flag.String("listen", "127.0.0.1:18473", "address to listen on")
	to := flag.String("to", "", "address to forward to")
	flag.Parse()
	if *to == "" {
		log.Fatal("-to is required")
	}
	ln, err := net.Listen("tcp", *listen)
	if err != nil {
		log.Fatal(err)
	}
	log.Printf("relaying %s -> %s", *listen, *to)
	for {
		c, err := ln.Accept()
		if err != nil {
			log.Print(err)
			time.Sleep(time.Second)
			continue
		}
		go func(c net.Conn) {
			defer c.Close()
			u, err := net.DialTimeout("tcp", *to, 10*time.Second)
			if err != nil {
				log.Printf("dial %s: %v", *to, err)
				return
			}
			defer u.Close()
			done := make(chan struct{}, 2)
			go func() { io.Copy(u, c); u.(*net.TCPConn).CloseWrite(); done <- struct{}{} }()
			go func() { io.Copy(c, u); c.(*net.TCPConn).CloseWrite(); done <- struct{}{} }()
			<-done
			<-done
		}(c)
	}
}
