# Croc Adaptive Screen Streaming

Chia sẻ màn hình chính từ Windows 10/11 x64 sang một máy Windows qua relay Croc. Máy gửi dùng FFmpeg để chụp desktop bằng `gdigrab` và mã hóa H.264. Máy nhận mở FFplay và hiển thị trong khi máy gửi vẫn tiếp tục chia sẻ. Hai máy dùng cùng một phiên Croc khi chương trình điều chỉnh bitrate, FPS hoặc độ phân giải.

## Chạy thử trên Windows

Giải nén bản phát hành và mở PowerShell trong thư mục `windows-amd64`. Cài FFmpeg và FFplay riêng trên hai máy. Máy A chạy relay trong một cửa sổ PowerShell trên mạng LAN:

```powershell
.\croc-adaptive.exe relay --host 0.0.0.0 --ports 9009,9010
```

Máy A mở cửa sổ thứ hai để chia sẻ desktop:

```powershell
.\croc-adaptive.exe stream send --screen 1 --relay 127.0.0.1:9009
```

Máy B nhập IPv4 của máy A và sau đó nhập mã nhận từ cửa sổ máy A:

```powershell
$relayHost = Read-Host 'IPv4 LAN cua may A'
.\croc-adaptive.exe stream receive --relay "${relayHost}:9009"
```

Dùng Ctrl+C để dừng phiên. Đóng cửa sổ FFplay cũng dừng phiên. Mạng Internet dùng cùng hai lệnh với địa chỉ IPv4 hoặc tên miền của relay bên ngoài. [Cài FFmpeg, cấu hình firewall, chạy relay Internet và xử lý lỗi](docs/SCREEN_WINDOWS_SETUP.md).

## Đường đi của video

```mermaid
flowchart LR
    A["Desktop → FFmpeg H.264"] --> B["Croc sender"]
    B <--> C["Croc relay"]
    C <--> D["Croc receiver"]
    D --> E["FFplay"]
```

Cơ chế rendezvous TCP của Croc ghép hai đầu. PAKE và xác nhận khóa chạy giữa hai CLI. Sau đó cả video và phản hồi được mã hóa đầu cuối bằng AES-GCM. Phiên dùng một kết nối TCP mỗi đầu tới relay, hai loại bản tin logic và hàng đợi có giới hạn. Receiver đo lượng byte video nhận được và phản hồi cho sender. Sender điều chỉnh cấu hình và khởi động một thế hệ H.264 mới tại điểm IDR. FFplay mở lại khi chuyển thế hệ nên người xem có thể thấy cửa sổ chớp hoặc tạm ngắt. [Kiến trúc, wire format, mô hình bảo mật và đánh đổi](docs/SCREEN_ARCHITECTURE.md).

## Build và kiểm thử

Dùng Go 1.27.3. Trên Linux/WSL, từ thư mục gốc:

```bash
go test ./src/screenshare ./src/comm ./src/codephrase ./src/pakekey ./src/adaptivevideo ./src/croc
GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -o croc-adaptive.exe .
GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -o croc-adaptive .
```

Bản kiểm thử Linux sử dụng mã hóa và giải mã FFmpeg thật qua relay Croc trên loopback. Các mục cần hai máy Windows, gồm thu màn hình bằng `gdigrab`, FFplay trên desktop và độ trễ glass-to-glass, có quy trình xác nhận riêng. [Kết quả kiểm thử và các tiêu chí còn mở](docs/SCREEN_TESTING.md).

## Tích hợp nhánh từ gói bàn giao

`source/` có toàn bộ snapshot dự án. Để đưa lịch sử commit vào repo GitHub đã clone, dùng bundle kèm gói. Chạy từ checkout sạch của fork, thay đường dẫn bundle bằng đường dẫn thực tế:

```bash
git fetch /path/to/screen-streaming.bundle feat/live-screen-streaming
git switch -c feat/live-screen-streaming FETCH_HEAD
```

Bundle tăng dần cần commit gốc `61dc1d3` đã có ở checkout. Nếu đã có nhánh trùng tên, có thể chọn tên nhánh cục bộ khác ở câu lệnh thứ hai.

## Chế độ truyền tệp legacy

`croc send` và nhận bằng mã Croc vẫn đi qua luồng truyền tệp hiện có. `send --video-deadline ... --video-variant ...` vẫn chọn một MP4 đã mã hóa sẵn, rồi truyền toàn bộ tệp. [Demo và cờ của chế độ adaptive MP4](docs/LEGACY_ADAPTIVE_VIDEO.md).

Dự án dựa trên Croc v11.6.6. [README upstream](README.upstream.md) · [Giấy phép MIT](LICENSE) · [Thông báo bên thứ ba](THIRD_PARTY_NOTICES.md).
