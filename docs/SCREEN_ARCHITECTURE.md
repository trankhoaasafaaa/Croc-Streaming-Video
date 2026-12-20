# Kiến trúc Croc Live Screen

| Khâu | Nguồn |
| --- | --- |
| CLI stream send/receive | [src/cli/stream.go](../src/cli/stream.go) |
| Relay, tạo phòng và chuyển tiếp TCP của Croc | [src/tcp/tcp.go](../src/tcp/tcp.go), `ConnectToTCPServerControlContext` |
| Framing Croc và đọc duplex | [src/comm/comm.go](../src/comm/comm.go), `ReceiveDuplex` |
| SPAKE2 và xác nhận khóa | [src/pakekey/pakekey.go](../src/pakekey/pakekey.go), wire envelope [src/message/message.go](../src/message/message.go) |
| Stream adapter, record nhị phân và AES-GCM | [src/screenshare/transport.go](../src/screenshare/transport.go), [src/crypt/crypt.go](../src/crypt/crypt.go) |
| Capture màn hình chính và quản lý FFmpeg/FFplay | [src/screenshare/media_windows.go](../src/screenshare/media_windows.go), [src/screenshare/media.go](../src/screenshare/media.go) |
| Điều phối, feedback, backpressure và chuyển thế hệ | [src/screenshare/session.go](../src/screenshare/session.go), [src/screenshare/queue.go](../src/screenshare/queue.go), [src/screenshare/adaptive.go](../src/screenshare/adaptive.go) |

`src/croc/croc.go` kết hợp PAKE với logic manifest, truyền chunk, tiếp tục tải và nhiều data socket. Tính năng stream dùng API Croc dưới lớp file-transfer, gồm relay TCP, framing, thư viện mã hóa và bộ dẫn xuất khóa mà Croc đã dùng cho file transfer và SSH. Thay đổi dùng chung gồm namespace mã nhận, mục đích PAKE riêng, một phương thức đọc duplex giữ deadline của writer, và một lệnh mới trong CLI. Luồng truyền tệp, adaptive MP4, SSH và store tiếp tục dùng các điểm vào hiện có.

## Phiên bảo mật

1. Sender tạo mã sáu từ từ bộ từ EFF của Croc. Hai từ đầu xác định tên phòng theo namespace riêng. Bốn từ còn lại là passphrase PAKE giữa hai peer. Cả hai CLI tham gia cùng một phòng trên relay.
2. Receiver mở PAKE giữa hai peer qua relay. `pakekey` ràng buộc purpose `peer-screen-v1`, hai vai trò, phòng, curve Ed25519, salt ngẫu nhiên 32 byte và các PAKE message vào transcript. Tag HMAC xác nhận khóa theo từng vai trò trước khi trao đổi bản tin ứng dụng.
3. HKDF-SHA-256 mở rộng khóa traffic của `pakekey` với nhãn `croc/screen/v1/session+sender-video+receiver-control` thành 16 byte session ID và hai khóa AES-256-GCM 32 byte cho hai chiều. Mỗi Croc frame chở nonce ngẫu nhiên 96 bit, ciphertext và tag GCM.
4. Receiver gửi `STREAM_HELLO` bên trong lớp AEAD. Sender trả `STREAM_START`, rồi gửi cấu hình và video. Sau khi xác thực tag GCM, đầu nhận kiểm tra version, session ID, channel, độ dài, loại và sequence tăng đúng một. Tổng số record mỗi chiều giới hạn ở 2³² − 1. Lỗi thương lượng, framing, tag hoặc sequence làm phiên dừng.

Relay được xem là bên không đáng tin. Nó thấy tên phòng, IP, kích cỡ bản tin và thời gian gửi. Nó có thể trì hoãn, đóng socket hoặc từ chối phục vụ. Video và control nằm trong AEAD giữa hai peer. Relay handshake chỉ phục vụ admission vào relay. Hai thiết bị đầu cuối cần tin cậy và mã nhận cần được gửi qua kênh riêng. Relay keepalive một byte được xử lý trong giai đoạn chờ peer dưới deadline chung.

## Wire protocol v1

Header 48 byte và payload nằm bên trong AES-GCM. Header ngoài 8 byte theo framing Croc hiện có. Các số nhiều byte dùng big-endian.

| Offset | Kích cỡ | Giá trị |
| --- | ---: | --- |
| 0 | 4 | Magic `CSCR` |
| 4 | 1 | Version `1` |
| 5 | 1 | Message kind |
| 6 | 1 | Channel `0` control hoặc `1` video |
| 7 | 1 | Reserved `0` |
| 8 | 16 | Session ID |
| 24 | 4 | Generation |
| 28 | 8 | Sequence từng chiều, bắt đầu ở 1 |
| 36 | 8 | Timestamp video µs từ đồng hồ đơn điệu sender, lấy lúc packetizer có AU hoàn chỉnh |
| 44 | 4 | Độ dài payload |

| Kind | Tên | Payload hoặc hành vi |
| ---: | --- | --- |
| 1 | STREAM_HELLO | Receiver đề nghị protocol v1 đã xác thực |
| 2 | STREAM_START | Sender chấp nhận |
| 3 | VIDEO_CONFIG | 1 byte profile và 4 byte bitrate mục tiêu theo kbps |
| 4 | VIDEO_DATA | Một access unit H.264 Annex B tối đa 512 KiB |
| 5 | FEEDBACK | Sáu uint32. Goodput kbps, FPS đưa vào player nhân 100, số AU đang đợi, tuổi AU đợi ms, độ trễ tương đối ms, sequence video cuối nhận |
| 6 | CONFIG_SWITCH | Generation tiếp theo, theo sau bằng VIDEO_CONFIG và AU bắt đầu tại IDR |
| 7 | REQUEST_IDR | Yêu cầu làm mới generation đang xem |
| 8 | STREAM_STOP | Dừng phiên |
| 9 | STREAM_ERROR | Thông báo chung tối đa 256 byte. Chi tiết ở terminal phía gặp lỗi. |

`src/comm` kiểm tra size trước cấp phát và dùng `io.ReadFull` cho header/body. Writer mỗi đầu tuần tự hóa record. Sender xử lý control đã chờ trước khi ghi thêm video. Phần video đã ghi vào TCP vẫn có thể chặn control cùng chiều. Nếu tách hai kết nối, `streamLink` giữ giao diện cho session. Thiết kế hai kết nối cần ràng buộc cả hai với cùng transcript, khóa tách theo hướng và kênh, và barrier cấu hình trước dữ liệu mỗi generation.

## Capture, mã hóa và phát

Sender gọi FFmpeg với vùng pixel của màn hình chính và tốc độ capture theo profile. Pipeline có một tiến trình capture/encoder và một read loop lấy AU từ stdout. Go không giữ hàng đợi ảnh thô. Khi đổi profile, FFmpeg mới lấy desktop hiện tại. Libx264 dùng ultrafast, zerolatency, GOP khoảng hai giây, B-frame tắt, và giới hạn bitrate bằng VBV. Scale/pad giữ tỷ lệ desktop. Encoder phát AUD trước mỗi access unit và lặp SPS/PPS ở IDR. Packetizer dùng AUD để tập hợp các NAL và các slice thuộc một hình.

Mỗi lần đổi cấu hình, kể cả chỉ đổi bitrate, sender dừng encoder cũ và mở FFmpeg mới. Sender tăng generation và gửi CONFIG_SWITCH, VIDEO_CONFIG, rồi AU đầu chứa SPS/PPS/IDR theo thứ tự. Receiver kiểm tra cấu trúc AU đầu rồi khởi động lại FFplay với FPS mới. Feedback của generation mới cùng FPS đầu vào cho biết player đã nhận dữ liệu. Cửa sổ có thể chớp, đổi vị trí hoặc tạm ngắt hình khi đổi generation. FFplay có probe ngắn, giới hạn buffer mặc định và frame dropping.

## Điều khiển thích ứng và hồi phục

| Profile | Kích cỡ | FPS tối đa | Bitrate danh định |
| --- | ---: | ---: | ---: |
| P0 | 640×360 | 5 | 250 kbps |
| P1 | 854×480 | 10 | 500 kbps |
| P2 | 1280×720 | 15 | 1.200 kbps |
| P3 | 1280×720 | 20 | 2.000 kbps |
| P4 | 1920×1080 | 20 | 3.500 kbps |

Bắt đầu tại P2. Receiver phản hồi mỗi giây. Sender tính EWMA với α=0,3 trên byte video **đã đến receiver**. Hai báo cáo nghẽn liên tiếp và cooldown ít nhất bốn giây cho phép giảm. Tín hiệu nghẽn gồm tuổi AU trong hai hàng đợi, relative lag và tuổi record chưa được receiver báo đã nhận. Mức giảm xét 70% target hiện tại và 70% EWMA. Nếu target giảm xuống dưới 60% mức danh định, chương trình hạ profile. P0 giữ sàn 150 kbps. Sau tám báo cáo ổn định và tối thiểu mười giây từ lần đổi trước, sender tăng bitrate từng bước hoặc thử profile cao hơn. Desktop ít thay đổi có thể không dùng hết bitrate được cấp, nên chỉ số goodput thấp riêng lẻ không kích hoạt giảm chất lượng.

Mỗi hàng đợi Go giữ tối đa 24 AU, mỗi AU tối đa 512 KiB, và phát hiện backlog tại 1,2 giây. Bộ đệm của FFmpeg, FFplay, hệ điều hành và relay nằm ngoài số này. Sender có thể bỏ toàn bộ phần generation chưa ghi TCP rồi đồng bộ lại bằng IDR mới. Receiver có thể bỏ phần còn lại của generation lỗi và gửi REQUEST_IDR. Khi nghẽn kéo dài, khi ghi TCP quá ba giây, khi đọc quá 12 giây, hoặc khi player không đồng bộ lại, CLI kết thúc phiên với lỗi. Mở phiên mới với mã mới sau khi TCP đứt.

FPS cấp player là ước lượng nhịp playback, có thể cao hơn FPS hiển thị khi FFplay bắt kịp. Relative lag dựa vào chênh lệch elapsed time giữa hai đầu đã lấy mốc đầu generation. Glass-to-glass cần đo độc lập bằng hình ảnh trên hai màn hình.
