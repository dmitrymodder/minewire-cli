package main

import (
	"bufio"
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"io"
	"net"
	"sync"
	"time"

	"github.com/hashicorp/yamux"
)

// --- PROTOCOL CONSTANTS ---
const (
	PROTOCOL_VERSION      = 773 // 1.21.10
	PID_SB_Handshake      = 0x00
	PID_SB_LoginStart     = 0x00
	PID_SB_ClientSettings = 0x08
	PID_SB_PluginMsg      = 0x0D
	PID_SB_PlayerPos      = 0x14
	PID_SB_KeepAlive      = 0x15

	PID_CB_LoginSuccess = 0x02
	PID_CB_JoinGame     = 0x29
	PID_CB_KeepAlive    = 0x24
	PID_CB_PlayerPos    = 0x3E
	PID_CB_ChunkData    = 0x25
)

var (
	session         *yamux.Session
	sessionLock     sync.Mutex
	lastKeepAliveID int64
	keepAliveLock   sync.Mutex
)

func maintainSession() {
	backoff := 3 * time.Second
	const maxBackoff = 30 * time.Second

	for {
		sessionLock.Lock()
		needsConnect := session == nil || session.IsClosed()
		sessionLock.Unlock()

		if needsConnect {
			s, err := connectToServer()
			if err == nil {
				sessionLock.Lock()
				session = s
				sessionLock.Unlock()
				fmt.Println("✅ Connected & Logged in as Player!")
				backoff = 3 * time.Second // reset after a successful connect
			} else {
				fmt.Printf("❌ Connect fail: %v (retrying in %s)\n", err, backoff)
				time.Sleep(backoff)
				if backoff < maxBackoff {
					backoff *= 2
					if backoff > maxBackoff {
						backoff = maxBackoff
					}
				}
				continue
			}
		}
		time.Sleep(3 * time.Second)
	}
}

func connectToServer() (*yamux.Session, error) {
	d := net.Dialer{Timeout: 10 * time.Second}
	conn, err := d.Dial("tcp", cfg.ServerAddress)
	if err != nil {
		return nil, err
	}

	if tcpConn, ok := conn.(*net.TCPConn); ok {
		tcpConn.SetNoDelay(true) // Disable Nagle
		tcpConn.SetKeepAlive(true)
		tcpConn.SetKeepAlivePeriod(30 * time.Second)
	}

	// 1. Handshake
	h := sha256.Sum256([]byte(cfg.Password))
	username := "Player" + hex.EncodeToString(h[:])[:8]

	buf := new(bytes.Buffer)
	WriteVarInt(buf, PROTOCOL_VERSION)
	WriteString(buf, "127.0.0.1")
	buf.Write([]byte{0x63, 0xDD})
	WriteVarInt(buf, 2)
	WritePacket(conn, PID_SB_Handshake, buf.Bytes())

	// 2. Login Start
	buf.Reset()
	WriteString(buf, username)
	WritePacket(conn, PID_SB_LoginStart, buf.Bytes())

	// 3. Consume packets sent by the server before the tunnel starts.
	// The current server (handler.go/startDeepCoverSession) sends THREE
	// packets in a row after a successful login:
	//   1. Login Success   (0x02)
	//   2. Join Game       (0x29)
	//   3. Player Position (0x3E) - synchronizes the simulated spawn position
	// Older server versions only sent the first two, so this used to be 2.
	// If this count doesn't match what the server actually sends, the
	// leftover packet gets fed straight into the yamux reader as if it were
	// tunnel data, and the session desyncs immediately.
	conn.SetReadDeadline(time.Now().Add(15 * time.Second))
	reader := bufio.NewReader(conn)
	packetsToRead := 3
	for packetsToRead > 0 {
		l, err := ReadVarInt(reader)
		if err != nil {
			conn.Close()
			return nil, err
		}
		_, err = io.ReadFull(reader, make([]byte, l))
		if err != nil {
			conn.Close()
			return nil, err
		}
		packetsToRead--
	}
	conn.SetReadDeadline(time.Time{})

	// 4. Client Settings
	buf.Reset()
	WriteString(buf, "en_US")
	WriteByte(buf, 8)
	WriteVarInt(buf, 0)
	WriteBool(buf, true)
	WriteByte(buf, 0x7F)
	WriteVarInt(buf, 1)
	WriteBool(buf, false)
	WriteBool(buf, true)
	WritePacket(conn, PID_SB_ClientSettings, buf.Bytes())

	// 5. Setup Tunnel
	key := sha256.Sum256([]byte(cfg.Password))
	block, _ := aes.NewCipher(key[:])
	aead, _ := cipher.NewGCM(block)

	pr, pw := io.Pipe()
	mc := &MinecraftConn{
		conn:      conn,
		r:         pr,
		w:         pw,
		aead:      aead,
		rawReader: reader,
		bucket:    newThrottleBucket(), // nil in fast mode - no throttling
	}

	go startBackgroundNoise(conn)
	go startReaderLoop(mc, pw, conn, aead)

	conf := yamux.DefaultConfig()
	conf.KeepAliveInterval = 30 * time.Second
	conf.ConnectionWriteTimeout = 15 * time.Second
	conf.MaxStreamWindowSize = 16 * 1024 * 1024
	conf.StreamOpenTimeout = 30 * time.Second
	return yamux.Client(mc, conf)
}

func startBackgroundNoise(conn net.Conn) {
	posTicker := time.NewTicker(1 * time.Second)
	kaTicker := time.NewTicker(5 * time.Second)
	defer posTicker.Stop()
	defer kaTicker.Stop()
	posX, posY, posZ := 100.5, 64.0, 100.5
	for {
		select {
		case <-posTicker.C:
			jitter := (float64(time.Now().UnixNano()%100) / 5000.0)
			b := new(bytes.Buffer)
			WriteDouble(b, posX+jitter)
			WriteDouble(b, posY)
			WriteDouble(b, posZ+jitter)
			WriteBool(b, true)
			WritePacket(conn, PID_SB_PlayerPos, b.Bytes())
		case <-kaTicker.C:
			keepAliveLock.Lock()
			idToSend := lastKeepAliveID
			keepAliveLock.Unlock()
			if idToSend != 0 {
				b := new(bytes.Buffer)
				WriteLong(b, idToSend)
				WritePacket(conn, PID_SB_KeepAlive, b.Bytes())
			}
		}
	}
}

func startReaderLoop(mc *MinecraftConn, pw *io.PipeWriter, conn net.Conn, aead cipher.AEAD) {
	defer pw.Close()
	defer conn.Close()
	var r io.ByteReader
	if br, ok := mc.rawReader.(io.ByteReader); ok {
		r = br
	} else {
		r = bufio.NewReader(mc.rawReader)
	}

	for {
		l, err := ReadVarInt(r)
		if err != nil {
			return
		}
		if l < 0 || l > 2097152 {
			return
		}

		data := make([]byte, l)
		_, err = io.ReadFull(mc.rawReader, data)
		if err != nil {
			return
		}

		pBuf := bytes.NewBuffer(data)
		pid, _ := ReadVarInt(pBuf)

		if pid == PID_CB_ChunkData {
			// Structure: X(4) + Z(4) + NBT(Heightmaps) + Size(VarInt) + Data
			if pBuf.Len() < 8 {
				continue
			}
			pBuf.Next(8) // Skip X, Z

			// --- SMART NBT SKIPPER ---
			// We must parse the NBT structure to skip it correctly
			if err := skipNBT(pBuf); err != nil {
				continue // Skip malformed packet
			}

			// Read Payload
			payloadSize, err := ReadVarInt(pBuf)
			if err != nil {
				continue
			}
			if pBuf.Len() < payloadSize {
				continue
			}

			enc := pBuf.Next(payloadSize)
			if len(enc) < aead.NonceSize() {
				continue
			}
			nonce := enc[:aead.NonceSize()]
			pt, err := aead.Open(nil, nonce, enc[aead.NonceSize():], nil)
			if err == nil {
				pw.Write(pt)
			}

		} else if pid == PID_CB_KeepAlive {
			var kId int64
			if pBuf.Len() >= 8 {
				binary.Read(pBuf, binary.BigEndian, &kId)
				keepAliveLock.Lock()
				lastKeepAliveID = kId
				keepAliveLock.Unlock()
			}
		}
		// Any other CB packet (e.g. Time Update) is intentionally ignored here -
		// it's just camouflage traffic from the server and carries no tunnel data.
	}
}

// Helper to recursively skip NBT tags
func skipNBT(r *bytes.Buffer) error {
	tagType, err := r.ReadByte() // Read Tag Type
	if err != nil {
		return err
	}

	if tagType == 0 {
		return nil
	} // TAG_End

	// Read Name (Short + Bytes) - Root compound usually has name (even empty)
	nameLen := int(binary.BigEndian.Uint16(r.Next(2)))
	r.Next(nameLen)

	return skipNBTPayload(r, tagType)
}

func skipNBTPayload(r *bytes.Buffer, tagType byte) error {
	switch tagType {
	case 1:
		r.Next(1) // Byte
	case 2:
		r.Next(2) // Short
	case 3:
		r.Next(4) // Int
	case 4:
		r.Next(8) // Long
	case 5:
		r.Next(4) // Float
	case 6:
		r.Next(8) // Double
	case 7: // Byte Array
		l := int(int32(binary.BigEndian.Uint32(r.Next(4))))
		r.Next(l)
	case 8: // String
		l := int(uint16(binary.BigEndian.Uint16(r.Next(2))))
		r.Next(l)
	case 9: // List
		subType, _ := r.ReadByte()
		l := int(int32(binary.BigEndian.Uint32(r.Next(4))))
		for i := 0; i < l; i++ {
			skipNBTPayload(r, subType)
		}
	case 10: // Compound
		for {
			subType, _ := r.ReadByte()
			if subType == 0 {
				break
			} // TAG_End
			// Name
			nLen := int(binary.BigEndian.Uint16(r.Next(2)))
			r.Next(nLen)
			skipNBTPayload(r, subType)
		}
	case 11: // Int Array
		l := int(int32(binary.BigEndian.Uint32(r.Next(4))))
		r.Next(l * 4)
	case 12: // Long Array
		l := int(int32(binary.BigEndian.Uint32(r.Next(4))))
		r.Next(l * 8)
	}
	return nil
}

type MinecraftConn struct {
	conn      net.Conn
	r         *io.PipeReader
	w         *io.PipeWriter
	aead      cipher.AEAD
	rawReader io.Reader
	bucket    *tokenBucket // nil in fast mode; set in realistic mode
}

func (mc *MinecraftConn) Read(b []byte) (int, error) { return mc.r.Read(b) }
func (mc *MinecraftConn) Write(b []byte) (int, error) {
	// Throttle upload to match the server's throttled download in realistic
	// mode (no-op when mc.bucket is nil, i.e. fast mode).
	mc.bucket.WaitN(len(b))

	nonce := make([]byte, mc.aead.NonceSize())
	rand.Read(nonce)
	encrypted := mc.aead.Seal(nonce, nonce, b, nil)
	buf := new(bytes.Buffer)
	WriteString(buf, "minecraft:brand")
	buf.Write(encrypted)
	err := WritePacket(mc.conn, PID_SB_PluginMsg, buf.Bytes())
	if err != nil {
		return 0, err
	}
	return len(b), nil
}
func (mc *MinecraftConn) Close() error                       { return mc.conn.Close() }
func (mc *MinecraftConn) LocalAddr() net.Addr                { return mc.conn.LocalAddr() }
func (mc *MinecraftConn) RemoteAddr() net.Addr               { return mc.conn.RemoteAddr() }
func (mc *MinecraftConn) SetDeadline(t time.Time) error      { return mc.conn.SetDeadline(t) }
func (mc *MinecraftConn) SetReadDeadline(t time.Time) error  { return mc.conn.SetReadDeadline(t) }
func (mc *MinecraftConn) SetWriteDeadline(t time.Time) error { return mc.conn.SetWriteDeadline(t) }
