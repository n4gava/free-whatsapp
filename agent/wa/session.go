package wa

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/store/sqlstore"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	waLog "go.mau.fi/whatsmeow/util/log"
	"google.golang.org/protobuf/proto"
	_ "modernc.org/sqlite"

	"freewhatsapp/protocol"
)

const (
	maxSendMedia      = 100 << 20
	maxReceiveMedia   = 100 << 20 // received attachments are held in memory whole
	sendMediaTimeout  = 60 * time.Second
	mediaEventTimeout = 2 * time.Minute // download + upload_url + PUT for one received message
)

type Emitter interface {
	Emit(connectionID, kind string, data any)
}

type Gateway interface {
	Call(ctx context.Context, req protocol.Envelope) (protocol.Envelope, error)
}

type QRSink interface {
	ShowQR(connectionID, code string)
	SetStatus(connectionID, status string)
}

type Session struct {
	id        string
	em        Emitter
	gw        Gateway
	qr        QRSink
	container *sqlstore.Container
	ctx       context.Context // set by Start, used by event handlers

	mu     sync.Mutex
	cli    *whatsmeow.Client // replaced when the QR flow is reopened
	status string
	closed bool // set by Close: background goroutines must not revive or emit for the session
}

// whatsmeow keeps device props and version in package globals shared by every session.
var setupOnce sync.Once

func setup(ctx context.Context) {
	store.SetOSInfo("FreeWhatsapp", [3]uint32{1, 0, 0})
	store.DeviceProps.HistorySyncConfig.FullSyncDaysLimit = proto.Uint32(30)
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if v, err := whatsmeow.GetLatestVersion(ctx, nil); err != nil {
		log.Printf("wa: latest WhatsApp Web version: %v (using built-in)", err)
	} else {
		store.SetWAVersion(*v)
	}
}

func waLogger(connectionID string) waLog.Logger {
	// WARN keeps QR codes (logged at DEBUG) and message content out of the logs.
	// shortcut: writes to stdout, not the agent's log; add an adapter if the agent logs to a file.
	return waLog.Stdout("wa/"+connectionID, "WARN", false)
}

func Open(ctx context.Context, dir, connectionID string, em Emitter, gw Gateway, qr QRSink) (*Session, error) {
	setupOnce.Do(func() { setup(ctx) })
	dsn := "file:" + filepath.Join(dir, "wa.db") + "?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)"
	container, err := sqlstore.New(ctx, "sqlite", dsn, waLogger(connectionID))
	if err != nil {
		return nil, err
	}
	dev, err := container.GetFirstDevice(ctx)
	if err != nil {
		container.Close()
		return nil, err
	}
	s := &Session{id: connectionID, em: em, gw: gw, qr: qr, container: container, ctx: context.Background()}
	s.newClient(dev)
	return s, nil
}

// newClient installs a client for dev; nil if the session was closed meanwhile.
func (s *Session) newClient(dev *store.Device) *whatsmeow.Client {
	cli := whatsmeow.NewClient(dev, waLogger(s.id))
	// Retry a failed first connect (no network at boot). Paired only: whatsmeow never auto-reconnects
	// an unpaired client, and the QR flow already reopens on the resulting disconnect.
	cli.InitialAutoReconnect = dev.ID != nil
	cli.PrePairCallback = s.prePair(cli)
	cli.AddEventHandler(func(evt any) { s.handle(cli, evt) })
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	s.cli = cli
	return cli
}

func (s *Session) client() *whatsmeow.Client {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cli
}

func (s *Session) isClosed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closed
}

// Start connects; an unpaired device shows QR codes until it is paired.
func (s *Session) Start(ctx context.Context) error {
	s.ctx = ctx
	return s.connect(s.client())
}

func (s *Session) connect(cli *whatsmeow.Client) error {
	if cli.Store.ID == nil {
		qrc, err := cli.GetQRChannel(s.ctx)
		if err != nil {
			return err
		}
		go s.watchQR(cli, qrc)
	}
	return cli.ConnectContext(s.ctx)
}

func (s *Session) watchQR(cli *whatsmeow.Client, qrc <-chan whatsmeow.QRChannelItem) {
	for item := range qrc {
		switch item.Event {
		case whatsmeow.QRChannelEventCode:
			if s.isClosed() {
				continue
			}
			s.qr.ShowQR(s.id, item.Code)
			s.setStatus(protocol.StatusWaitingQR, "", "")
		case whatsmeow.QRChannelSuccess.Event:
		case whatsmeow.QRChannelTimeout.Event:
			// Keep offering codes until someone scans; the old client disconnects itself.
			if s.ctx.Err() == nil {
				go s.reopen(cli)
			}
		default:
			log.Printf("wa %s: QR channel ended: %s %v", s.id, item.Event, item.Error)
		}
	}
}

// reopen replaces cli with a fresh client (and a fresh device if cli's was deleted) and restarts the QR flow.
func (s *Session) reopen(cli *whatsmeow.Client) {
	if s.client() != cli || s.isClosed() {
		return // already replaced, or revoked/shut down
	}
	cli.RemoveEventHandlers()
	cli.Disconnect()
	dev := cli.Store
	if dev.Deleted || dev.ID != nil {
		dev = s.container.NewDevice()
	}
	next := s.newClient(dev)
	if next == nil {
		return
	}
	if err := s.connect(next); err != nil {
		log.Printf("wa %s: reopen QR flow: %v", s.id, err)
	}
	if s.isClosed() { // Close ran during connect and may have disconnected next before it connected
		next.Disconnect()
	}
}

// emit drops events of a closed session: the manager may already have wiped its outbox.
func (s *Session) emit(kind string, data any) {
	if !s.isClosed() {
		s.em.Emit(s.id, kind, data)
	}
}

func (s *Session) setStatus(status, jid, reason string) {
	s.mu.Lock()
	same := s.status == status || s.closed
	s.status = status
	s.mu.Unlock()
	if same {
		return
	}
	s.qr.SetStatus(s.id, status)
	s.emit(protocol.KindConnectionStatus, protocol.ConnectionStatusData{Status: status, JID: jid, Reason: reason})
}

// Status is the last connection status emitted.
func (s *Session) Status() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.status
}

func (s *Session) handle(cli *whatsmeow.Client, evt any) {
	switch v := evt.(type) {
	case *events.Connected:
		if cli.Store.ID != nil {
			s.setStatus(protocol.StatusConnected, cli.Store.ID.ToNonAD().String(), "")
		}
	case *events.LoggedOut:
		s.setStatus(protocol.StatusLoggedOut, "", v.Reason.String())
		go s.reopen(cli)
	case *events.Message:
		// "peer" messages are phone-to-companion sync traffic, never chat content.
		if Ignored(v.Info.Chat) || v.Info.Category == "peer" {
			return
		}
		if dm, _, _ := mediaOf(v.Message); dm != nil {
			go s.emitMessage(cli, v, false) // media work must not block whatsmeow's event loop
		} else {
			s.emitMessage(cli, v, false)
		}
	case *events.Receipt:
		if Ignored(v.Chat) {
			return
		}
		if sd, ok := StatusData(v, s.contact(cli, v.MessageSource, "")); ok {
			s.emit(protocol.KindMessageStatus, sd)
		}
	case *events.HistorySync:
		now := time.Now()
		for _, conv := range v.Data.GetConversations() {
			chat, err := types.ParseJID(conv.GetID())
			if err != nil || Ignored(chat) {
				continue
			}
			for _, hm := range conv.GetMessages() {
				m, err := cli.ParseWebMessage(chat, hm.GetMessage())
				if err != nil || m.Message == nil || !WithinHistoryWindow(m.Info.Timestamp, now) {
					continue
				}
				s.emitMessage(cli, m, true)
			}
		}
	}
}

// prePair runs inside whatsmeow's pairing, before the device is stored: a pairing the gateway
// does not lock to this connection is never completed, so nothing is saved or emitted for it.
func (s *Session) prePair(cli *whatsmeow.Client) func(types.JID, string, string) bool {
	return func(jid types.JID, _, _ string) bool {
		jid = jid.ToNonAD()
		ctx, cancel := context.WithTimeout(s.ctx, 20*time.Second)
		defer cancel()
		var res protocol.PairCheckResult
		err := s.call(ctx, protocol.TypePairCheck, protocol.PairCheck{JID: jid.String()}, &res)
		accept, status, reason := decidePair(res, err)
		if accept {
			return true
		}
		if err != nil {
			log.Printf("wa %s: pair_check: %v", s.id, err)
			s.setStatus(status, "", reason)
			go s.reopen(cli)
			return false
		}
		s.setStatus(status, jid.String(), reason) // number_mismatch: no new QR
		return false
	}
}

// decidePair fails closed: only an explicit OK from the gateway accepts the pairing.
func decidePair(res protocol.PairCheckResult, err error) (accept bool, status, reason string) {
	switch {
	case err != nil:
		return false, protocol.StatusLoggedOut, "pair_check_unavailable"
	case !res.OK:
		return false, protocol.StatusNumberMismatch, ""
	}
	return true, "", ""
}

// call sends a request to the gateway and decodes its response into out.
func (s *Session) call(ctx context.Context, typ string, payload, out any) error {
	req, err := protocol.NewRequest(typ, s.id, payload)
	if err != nil {
		return err
	}
	resp, err := s.gw.Call(ctx, req)
	if err != nil {
		return err
	}
	if resp.Error != nil {
		return resp.Error
	}
	return resp.Decode(out)
}

func (s *Session) emitMessage(cli *whatsmeow.Client, evt *events.Message, history bool) {
	push := ""
	if !evt.Info.IsFromMe {
		push = evt.Info.PushName
	}
	md, err := MessageData(evt, s.contact(cli, evt.Info.MessageSource, push))
	if err != nil {
		log.Printf("wa %s: map message %s: %v", s.id, evt.Info.ID, err)
		return
	}
	// shortcut: history media is not uploaded (old media is often expired); the message still carries its metadata.
	if !history {
		md.Media = s.uploadMedia(cli, evt)
	}
	s.emit(MessageKind(evt, history), md)
}

func mediaOf(m *waE2E.Message) (dm whatsmeow.DownloadableMessage, mime, fileName string) {
	switch {
	case m.GetImageMessage() != nil:
		return m.ImageMessage, m.ImageMessage.GetMimetype(), ""
	case m.GetVideoMessage() != nil:
		return m.VideoMessage, m.VideoMessage.GetMimetype(), ""
	case m.GetAudioMessage() != nil:
		return m.AudioMessage, m.AudioMessage.GetMimetype(), ""
	case m.GetDocumentMessage() != nil:
		return m.DocumentMessage, m.DocumentMessage.GetMimetype(), m.DocumentMessage.GetFileName()
	case m.GetStickerMessage() != nil:
		return m.StickerMessage, m.StickerMessage.GetMimetype(), ""
	}
	return nil, "", ""
}

// mediaTooLarge uses the size the sender declared; whatsmeow downloads the whole file into memory.
func mediaTooLarge(dm whatsmeow.DownloadableMessage) bool {
	l, ok := dm.(interface{ GetFileLength() uint64 })
	return ok && l.GetFileLength() > maxReceiveMedia
}

// uploadMedia copies a received attachment to the gateway's storage; on failure the message
// is still emitted, without Media.
func (s *Session) uploadMedia(cli *whatsmeow.Client, evt *events.Message) *protocol.MediaRef {
	dm, mime, name := mediaOf(evt.Message)
	if dm == nil {
		return nil
	}
	if mediaTooLarge(dm) {
		log.Printf("wa %s: media of message %s over 100 MB: not downloaded", s.id, evt.Info.ID)
		return nil
	}
	if mime == "" {
		mime = "application/octet-stream"
	}
	ctx, cancel := context.WithTimeout(s.ctx, mediaEventTimeout)
	defer cancel()
	ref, err := func() (*protocol.MediaRef, error) {
		data, err := cli.Download(ctx, dm)
		if err != nil {
			return nil, fmt.Errorf("download: %w", err)
		}
		var u protocol.UploadURLResult
		if err := s.call(ctx, protocol.TypeUploadURL, protocol.UploadURL{ContentType: mime, Size: int64(len(data))}, &u); err != nil {
			return nil, fmt.Errorf("upload_url: %w", err)
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPut, u.URL, bytes.NewReader(data))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", mime)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return nil, fmt.Errorf("put: %w", err)
		}
		resp.Body.Close()
		if resp.StatusCode/100 != 2 {
			return nil, fmt.Errorf("put: status %d", resp.StatusCode)
		}
		return &protocol.MediaRef{ObjectKey: u.ObjectKey, MimeType: mime, FileName: name, Size: int64(len(data))}, nil
	}()
	if err != nil {
		log.Printf("wa %s: media of message %s: %v", s.id, evt.Info.ID, err)
	}
	return ref
}

// contact resolves a JID to phone + LID + push name; the empty JID is the session's own account.
// src supplies the alternate address carried by the event; pushName is the sender's, if known.
func (s *Session) contact(cli *whatsmeow.Client, src types.MessageSource, pushName string) func(types.JID) protocol.Contact {
	return func(j types.JID) protocol.Contact {
		ctx := s.ctx
		var c protocol.Contact
		set := func(x types.JID) {
			switch x.Server {
			case types.DefaultUserServer:
				c.Phone = x.User
			case types.HiddenUserServer:
				c.LID = x.User
			}
		}
		if j.IsEmpty() {
			if cli.Store.ID != nil {
				set(cli.Store.ID.ToNonAD())
			}
			set(cli.Store.LID.ToNonAD())
			c.PushName = cli.Store.PushName
			return c
		}
		j = j.ToNonAD()
		set(j)
		// Outgoing: j is the chat, i.e. the recipient. Incoming DM: j is the chat, i.e. the sender.
		if src.IsFromMe {
			set(src.RecipientAlt.ToNonAD())
		} else {
			set(src.SenderAlt.ToNonAD())
		}
		if c.Phone == "" && c.LID != "" {
			pn, _ := cli.Store.LIDs.GetPNForLID(ctx, types.NewJID(c.LID, types.HiddenUserServer))
			set(pn)
		}
		if c.LID == "" && c.Phone != "" {
			lid, _ := cli.Store.LIDs.GetLIDForPN(ctx, types.NewJID(c.Phone, types.DefaultUserServer))
			set(lid)
		}
		c.PushName = pushName
		if c.PushName == "" {
			if ci, err := cli.Store.Contacts.GetContact(ctx, j); err == nil {
				c.PushName = ci.PushName
			}
		}
		return c
	}
}

func (s *Session) SendText(ctx context.Context, p protocol.SendText) (protocol.SendResult, error) {
	cli := s.client()
	to, err := resolve(ctx, cli, p.To)
	if err != nil {
		return protocol.SendResult{}, err
	}
	return send(ctx, cli, to, &waE2E.Message{Conversation: proto.String(p.Text)})
}

func (s *Session) SendMedia(ctx context.Context, p protocol.SendMedia) (protocol.SendResult, error) {
	var mt whatsmeow.MediaType
	switch p.Kind {
	case "image":
		mt = whatsmeow.MediaImage
	case "video":
		mt = whatsmeow.MediaVideo
	case "audio":
		mt = whatsmeow.MediaAudio
	case "document":
		mt = whatsmeow.MediaDocument
	default:
		return protocol.SendResult{}, &protocol.Error{Code: protocol.ErrCodeBadRequest, Message: "unknown media kind: " + p.Kind}
	}
	cli := s.client()
	to, err := resolve(ctx, cli, p.To)
	if err != nil {
		return protocol.SendResult{}, err
	}
	data, ctype, err := fetch(ctx, p.URL)
	if err != nil {
		return protocol.SendResult{}, err
	}
	mime := p.MimeType
	if mime == "" {
		mime = ctype
	}
	up, err := cli.Upload(ctx, data, mt)
	if err != nil {
		return protocol.SendResult{}, err
	}
	var caption *string
	if p.Caption != "" {
		caption = proto.String(p.Caption)
	}
	var msg waE2E.Message
	switch p.Kind {
	case "image":
		msg.ImageMessage = &waE2E.ImageMessage{URL: &up.URL, DirectPath: &up.DirectPath, MediaKey: up.MediaKey,
			FileEncSHA256: up.FileEncSHA256, FileSHA256: up.FileSHA256, FileLength: &up.FileLength, Mimetype: &mime, Caption: caption}
	case "video":
		msg.VideoMessage = &waE2E.VideoMessage{URL: &up.URL, DirectPath: &up.DirectPath, MediaKey: up.MediaKey,
			FileEncSHA256: up.FileEncSHA256, FileSHA256: up.FileSHA256, FileLength: &up.FileLength, Mimetype: &mime, Caption: caption,
			StreamingSidecar: up.StreamingSidecar}
	case "audio":
		msg.AudioMessage = &waE2E.AudioMessage{URL: &up.URL, DirectPath: &up.DirectPath, MediaKey: up.MediaKey,
			FileEncSHA256: up.FileEncSHA256, FileSHA256: up.FileSHA256, FileLength: &up.FileLength, Mimetype: &mime, PTT: proto.Bool(true)}
	case "document":
		msg.DocumentMessage = &waE2E.DocumentMessage{URL: &up.URL, DirectPath: &up.DirectPath, MediaKey: up.MediaKey,
			FileEncSHA256: up.FileEncSHA256, FileSHA256: up.FileSHA256, FileLength: &up.FileLength, Mimetype: &mime, Caption: caption,
			FileName: proto.String(p.FileName)}
	}
	return send(ctx, cli, to, &msg)
}

func send(ctx context.Context, cli *whatsmeow.Client, to types.JID, msg *waE2E.Message) (protocol.SendResult, error) {
	resp, err := cli.SendMessage(ctx, to, msg)
	if err != nil {
		return protocol.SendResult{}, err
	}
	return protocol.SendResult{MessageID: resp.ID, JID: to.String(), Timestamp: resp.Timestamp}, nil
}

// fetch downloads a media URL for sending, capped at maxSendMedia bytes.
func fetch(ctx context.Context, url string) ([]byte, string, error) {
	ctx, cancel := context.WithTimeout(ctx, sendMediaTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, "", &protocol.Error{Code: protocol.ErrCodeBadRequest, Message: "invalid media url"}
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, "", fmt.Errorf("fetch media: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, "", &protocol.Error{Code: protocol.ErrCodeBadRequest, Message: fmt.Sprintf("media url returned status %d", resp.StatusCode)}
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxSendMedia+1))
	if err != nil {
		return nil, "", fmt.Errorf("fetch media: %w", err)
	}
	if len(data) > maxSendMedia {
		return nil, "", &protocol.Error{Code: protocol.ErrCodeBadRequest, Message: "media larger than 100 MB"}
	}
	ctype := resp.Header.Get("Content-Type")
	if ctype == "" {
		ctype = http.DetectContentType(data)
	}
	return data, ctype, nil
}

var errNotOnWhatsApp = &protocol.Error{Code: protocol.ErrCodeNotOnWhatsApp, Message: "number is not on WhatsApp"}

func lookup(ctx context.Context, cli *whatsmeow.Client, phone string) (types.JID, bool, error) {
	phone = strings.TrimPrefix(phone, "+")
	if phone == "" {
		return types.JID{}, false, &protocol.Error{Code: protocol.ErrCodeBadRequest, Message: "empty phone"}
	}
	res, err := cli.IsOnWhatsApp(ctx, []string{"+" + phone})
	if err != nil {
		return types.JID{}, false, err
	}
	if len(res) == 0 || !res[0].IsIn {
		return types.JID{}, false, nil
	}
	return res[0].JID, true, nil
}

func resolve(ctx context.Context, cli *whatsmeow.Client, phone string) (types.JID, error) {
	jid, ok, err := lookup(ctx, cli, phone)
	if err == nil && !ok {
		err = errNotOnWhatsApp
	}
	return jid, err
}

func (s *Session) CheckNumber(ctx context.Context, p protocol.CheckNumber) (protocol.CheckNumberResult, error) {
	jid, ok, err := lookup(ctx, s.client(), p.Phone)
	if err != nil || !ok {
		return protocol.CheckNumberResult{}, err
	}
	return protocol.CheckNumberResult{Exists: true, JID: jid.String()}, nil
}

func (s *Session) Logout(ctx context.Context) error {
	err := s.client().Logout(ctx)
	if errors.Is(err, whatsmeow.ErrNotLoggedIn) {
		return nil
	}
	return err
}

func (s *Session) Close() {
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	cli := s.client()
	cli.RemoveEventHandlers()
	cli.Disconnect()
	s.container.Close()
}
