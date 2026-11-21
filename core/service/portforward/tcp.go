package portforward

import (
	"context"
	"errors"
	"io"
	"net"
	"sync/atomic"
	"time"

	"github.com/pion/webrtc/v4"
	"lanlink/core/transport"
)

const (
	tcpData byte = iota
	tcpFIN
	tcpFINAck
	tcpReady
	tcpHello
	tcpCredit
	tcpWindow = 32
	tcpChunk  = 16 * 1024
)

func (s *Service) acceptTCP() {
	for {
		conn, err := s.listener.Accept()
		if err != nil {
			return
		}
		if !localTCPSource(conn.RemoteAddr(), s.localIPs) {
			_ = conn.Close()
			continue
		}
		select {
		case s.tcpSlots <- struct{}{}:
			go func() {
				defer func() { <-s.tcpSlots }()
				s.guestTCP(conn)
			}()
		default:
			s.log("本机 TCP 连接数已达上限")
			_ = conn.Close()
		}
	}
}

func (s *Service) guestTCP(conn net.Conn) {
	s.log(transport.DiagnosticPrefix + "访客已收到本机游戏的 TCP 连接")
	label, err := s.tunnelLabel("tcp", tcpPrefix)
	if err != nil {
		_ = conn.Close()
		s.log("%v", err)
		return
	}
	ctx, cancel := context.WithTimeout(s.ctx, 15*time.Second)
	dc, err := s.network.Open(ctx, s.network.HostID(), label, nil)
	cancel()
	if err != nil {
		_ = conn.Close()
		s.log(transport.DiagnosticPrefix+"访客打开房主游戏通道失败（%s）", transport.DiagnosticCause(err))
		s.log("无法连接房主：%v", err)
		return
	}
	ch := s.attach(s.network.HostID(), dc)
	if ch == nil {
		_ = conn.Close()
		return
	}
	s.bindTCP(ch, conn)
	<-ch.ctx.Done()
}

func (s *Service) hostTCP(peer string, dc *webrtc.DataChannel) {
	ch := s.attach(peer, dc)
	if ch != nil {
		s.bindTCP(ch, nil)
	}
}

func (s *Service) bindTCP(ch *session, conn net.Conn) {
	guestConn := conn
	// Per-stream credits keep unread game sockets from consuming SCTP's
	// association-wide receive window. Credit frames are handled immediately,
	// even when the TCP writer is blocked. OnMessage must never wait on TCP.
	frames := make(chan []byte, tcpWindow+8)
	credits := make(chan struct{}, tcpWindow)
	for i := 0; i < tcpWindow; i++ {
		credits <- struct{}{}
	}
	ch.onMessage(func(message webrtc.DataChannelMessage) {
		if message.IsString || len(message.Data) == 0 || len(message.Data) > tcpChunk+1 {
			ch.close()
			return
		}
		if message.Data[0] == tcpCredit {
			if len(message.Data) != 1 {
				ch.close()
				return
			}
			select {
			case credits <- struct{}{}:
			default:
				ch.close() // Peer granted more than the negotiated fixed window.
			}
			return
		}
		frame := append([]byte(nil), message.Data...)
		select {
		case frames <- frame:
		default:
			ch.close() // Invalid peer exceeded the bounded per-stream window.
		}
	})
	// An unopened channel must not hold a local game socket forever.
	go func() {
		timer := time.NewTimer(20 * time.Second)
		defer timer.Stop()
		select {
		case <-timer.C:
			if ch.dc.ReadyState() != webrtc.DataChannelStateOpen {
				ch.close()
			}
		case <-ch.ctx.Done():
		}
		if guestConn != nil && ch.ctx.Err() != nil {
			_ = guestConn.Close()
		}
	}()
	onOpen(ch, func() {
		defer ch.close()
		guest := conn != nil
		if guest {
			// Only send after the receive callback is installed. The host must
			// not proactively send READY while Open is still returning locally.
			if err := ch.send([]byte{tcpHello}); err != nil {
				return
			}
		} else {
			if !waitTCPHandshake(ch, frames, tcpHello) {
				return
			}
			target, ok := s.gameTarget()
			if !ok {
				s.log(transport.DiagnosticPrefix + "房主尚未发现游戏端口，请确认游戏已对局域网开放")
				return
			}
			var err error
			dialer := net.Dialer{Timeout: 10 * time.Second}
			conn, err = dialer.DialContext(ch.ctx, "tcp4", target)
			if err != nil {
				s.log(transport.DiagnosticPrefix+"连接房主本机游戏 TCP 服务失败（%s）", transport.DiagnosticCause(err))
				s.log("无法连接房主本机游戏 TCP 地址 %s：%v", target, err)
				return
			}
		}
		defer conn.Close()
		go func() { <-ch.ctx.Done(); _ = conn.Close() }()
		if guest {
			if !waitTCPHandshake(ch, frames, tcpReady) {
				s.log(transport.DiagnosticPrefix + "等待房主游戏端口超时或握手无效")
				return
			}
		} else if err := ch.send([]byte{tcpReady}); err != nil {
			return
		}
		s.log(transport.DiagnosticPrefix + "游戏 TCP 握手成功，已开始转发")
		var sentFIN atomic.Bool
		readResult := make(chan error, 1)
		go func() { readResult <- copyTCPToChannel(conn, ch, &sentFIN, credits) }()
		remoteFIN, acknowledged := false, false
		for {
			select {
			case <-ch.ctx.Done():
				return
			case err := <-readResult:
				if err != nil {
					s.log("TCP 转发中断：%v", err)
					return
				}
				readResult = nil
			case frame := <-frames:
				switch frame[0] {
				case tcpData:
					if remoteFIN || len(frame) == 1 {
						return
					}
					_ = conn.SetWriteDeadline(time.Now().Add(30 * time.Second))
					if err := writeAll(conn, frame[1:]); err != nil {
						return
					}
					if err := ch.send([]byte{tcpCredit}); err != nil {
						return
					}
				case tcpFIN:
					if remoteFIN || len(frame) != 1 {
						return
					}
					remoteFIN = true
					if tcp, ok := conn.(*net.TCPConn); ok {
						if err := tcp.CloseWrite(); err != nil {
							return
						}
					}
					if err := ch.send([]byte{tcpFINAck}); err != nil {
						return
					}
				case tcpFINAck:
					if !sentFIN.Load() || acknowledged || len(frame) != 1 {
						return
					}
					acknowledged = true
				default:
					return
				}
				if remoteFIN && acknowledged {
					return
				}
			}
		}
	})
}

func waitTCPHandshake(ch *session, frames <-chan []byte, expected byte) bool {
	timer := time.NewTimer(15 * time.Second)
	defer timer.Stop()
	select {
	case frame := <-frames:
		return len(frame) == 1 && frame[0] == expected
	case <-ch.ctx.Done():
	case <-timer.C:
	}
	return false
}

func copyTCPToChannel(conn net.Conn, ch *session, sentFIN *atomic.Bool, credits <-chan struct{}) error {
	buffer := make([]byte, tcpChunk+1)
	buffer[0] = tcpData
	for {
		n, err := conn.Read(buffer[1:])
		if n > 0 {
			timer := time.NewTimer(30 * time.Second)
			select {
			case <-credits:
				timer.Stop()
			case <-ch.ctx.Done():
				timer.Stop()
				return ch.ctx.Err()
			case <-timer.C:
				return errors.New("游戏接收端超过 30 秒未释放 TCP 转发额度")
			}
			if sendErr := ch.send(buffer[:n+1]); sendErr != nil {
				return sendErr
			}
		}
		if errors.Is(err, io.EOF) {
			sentFIN.Store(true)
			return ch.send([]byte{tcpFIN})
		}
		if err != nil {
			return err
		}
	}
}

func writeAll(conn net.Conn, data []byte) error {
	for len(data) != 0 {
		n, err := conn.Write(data)
		if err != nil {
			return err
		}
		if n == 0 {
			return io.ErrShortWrite
		}
		data = data[n:]
	}
	return nil
}
