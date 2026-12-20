# Demo Croc Live Screen trên hai máy Windows

Máy A chia sẻ màn hình chính. Máy B xem bằng FFplay. Cả hai dùng Windows 10 hoặc 11 x64 và cùng phiên bản `croc-adaptive.exe`. PowerShell chạy trực tiếp trên Windows. WSL chỉ hữu ích khi build từ source.

## Cài FFmpeg và FFplay

1. Tải bản ZIP Windows x64 có FFmpeg, FFplay và libx264. Trang tải FFmpeg dẫn tới các nhà cung cấp bản Windows. Bản release Essentials của Gyan chứa FFmpeg, FFplay và libx264. [FFmpeg Download](https://ffmpeg.org/download.html) · [Gyan Windows builds](https://www.gyan.dev/ffmpeg/builds/).
2. Giải nén vào một thư mục bạn kiểm soát. Ví dụ, nếu `ffmpeg.exe` nằm tại `C:\Tools\ffmpeg\bin\ffmpeg.exe`, thêm `C:\Tools\ffmpeg\bin` vào biến `Path` của tài khoản trong **Edit environment variables for your account**, rồi mở lại PowerShell. Để thử trong một cửa sổ hiện tại, chạy `$env:Path = "C:\Tools\ffmpeg\bin;$env:Path"`.
3. Kiểm tra phụ thuộc và hai chế độ trong thư mục `windows-amd64` của gói:

```powershell
Get-Command ffmpeg.exe, ffplay.exe
ffmpeg -hide_banner -devices 2>&1 | Select-String gdigrab
ffmpeg -hide_banner -encoders 2>&1 | Select-String libx264
ffplay -version
.\croc-adaptive.exe stream send --help
.\croc-adaptive.exe stream receive --help
```

Các dòng `gdigrab` và `libx264` phải có kết quả trên máy gửi. FFplay phải chạy được trên máy nhận. Có thể kiểm tra capture riêng ngay trên desktop tương tác của máy A:

```powershell
ffmpeg -hide_banner -f gdigrab -framerate 5 -i desktop -t 2 -an -c:v libx264 -f null NUL
```

Lệnh kiểm tra này dùng desktop ảo tổng hợp các màn hình, còn CLI giới hạn vùng capture vào màn hình chính. Chạy demo với màn hình đang mở khóa. Tránh hiển thị thông tin riêng tư trong lúc chia sẻ.

## LAN

1. Kết nối cả hai máy vào cùng mạng. Trên A, chạy `ipconfig` và ghi IPv4 của adapter Wi-Fi/Ethernet đang dùng. Nếu Windows Firewall chưa cho kết nối đến relay, mở PowerShell bằng quyền administrator trên A và thêm rule chỉ cho mạng Private và LocalSubnet:

```powershell
New-NetFirewallRule -DisplayName 'Croc Screen LAN 9009' -Direction Inbound -Protocol TCP -LocalPort 9009 -RemoteAddress LocalSubnet -Profile Private -Action Allow
```

2. Trên A, cửa sổ **Relay**:

```powershell
.\croc-adaptive.exe relay --host 0.0.0.0 --ports 9009,9010
```

Relay CLI của fork yêu cầu ít nhất hai cổng lắng nghe. Stream chỉ kết nối TCP 9009. Giữ 9010 ở phía máy relay nếu demo chỉ chạy stream. Truyền tệp legacy có thể cần mở thêm cổng dữ liệu.

3. Trên A, cửa sổ **Sender**:

```powershell
.\croc-adaptive.exe stream send --screen 1 --relay 127.0.0.1:9009
```

4. Trên B, cửa sổ **Receiver**:

```powershell
$relayHost = (Read-Host 'IPv4 LAN cua may A').Trim()
Test-NetConnection -ComputerName $relayHost -Port 9009
.\croc-adaptive.exe stream receive --relay "${relayHost}:9009"
```

Khi `TcpTestSucceeded` là `True`, nhập mã nhận của A vào lời nhắc ẩn trên B rồi Enter. Mã gồm sáu từ, được in lúc phòng relay sẵn sàng. B có ba phút để vào. Sau khi xem xong, Ctrl+C trong sender hoặc đóng FFplay. Ctrl+C trong cửa sổ relay để tắt relay. [Cấu hình Windows Firewall](https://learn.microsoft.com/en-us/windows/security/operating-system-security/network-security/windows-firewall/configure-with-command-line) · [Test-NetConnection](https://learn.microsoft.com/en-us/powershell/module/nettcpip/test-netconnection).

## Internet trên hai mạng

Dùng relay riêng nếu muốn cùng phiên bản relay đã kiểm thử trong lab. Gói phát hành có binary Linux x64 cho VPS Ubuntu/Debian x64. FFmpeg không cần cài trên máy chỉ làm relay. Chép `linux-amd64/croc-adaptive` vào VPS, rồi chạy:

```bash
chmod +x ./croc-adaptive
read -rsp 'Croc relay access password: ' CROC_PASS
printf '\n'
export CROC_PASS
./croc-adaptive relay --host 0.0.0.0 --ports 9009,9010
```

Trong firewall của nhà cung cấp VPS, bật inbound TCP 9009 đến VPS cho các IP nguồn của hai mạng demo. Nếu máy dùng UFW và đã bật, thêm rule TCP 9009 tương ứng. Ví dụ có giới hạn IP nguồn:

```bash
read -rp 'Public IPv4 cua thiet bi demo: ' demo_source_ip
sudo ufw allow from "$demo_source_ip" to any port 9009 proto tcp
```

Áp dụng cho cả hai IP nguồn. Giữ SSH quản trị theo cấu hình hiện tại. A dùng Wi-Fi nhà, B dùng hotspot. Trên cả A và B, chạy trong PowerShell:

```powershell
$relayHost = (Read-Host 'IPv4 public hoac ten mien VPS').Trim()
$env:CROC_PASS = Read-Host 'Mat khau admission cua relay'
Test-NetConnection -ComputerName $relayHost -Port 9009
```

Máy A:

```powershell
.\croc-adaptive.exe stream send --screen 1 --relay "${relayHost}:9009"
```

Máy B:

```powershell
.\croc-adaptive.exe stream receive --relay "${relayHost}:9009"
```

Nhập mã nhận khi được nhắc. Mật khẩu admission do bạn đặt trên relay và mã nhận do sender sinh phục vụ hai bước khác nhau. Chỉ VPS cần nhận kết nối đến. A và B chỉ kết nối ra ngoài. Dừng relay bằng Ctrl+C trong terminal VPS và xóa biến môi trường bằng `unset CROC_PASS`. Trên A và B có thể chạy `Remove-Item Env:CROC_PASS -ErrorAction SilentlyContinue` sau demo.

Có thể dùng relay Croc công cộng bằng cách truyền cùng địa chỉ `host:port` và cài đặt mật khẩu admission phù hợp ở hai đầu. Các địa chỉ public của fork hiện nằm trong [src/publicrelay/publicrelay.go](../src/publicrelay/publicrelay.go). Kiểm tra cả khả năng kết nối lẫn một phiên stream thực tế trước khi chọn relay công cộng cho buổi demo.

## Cấu hình và xử lý lỗi

| Tình huống | Cách xử lý |
| --- | --- |
| CLI báo thiếu FFmpeg hoặc FFplay | Kiểm tra `Get-Command` và PATH của cửa sổ đang chạy. FFmpeg cần có `libx264` và `gdigrab`. |
| TCP 9009 không kết nối | Xác nhận IP, relay đang chạy, firewall và Wi-Fi có client isolation hay không. Dùng hotspot/VPS khi mạng trường chặn thiết bị ngang hàng. |
| Relay vào được nhưng không xác thực peer | Kiểm tra hai đầu dùng cùng relay, chạy lệnh `stream` và nhập đầy đủ mã mới. |
| FFmpeg không đọc được desktop | Chạy test capture, giữ desktop mở khóa và chạy ứng dụng từ Windows tương tác. Nếu vừa đổi màn hình, DPI hoặc kích cỡ, mở phiên mới. |
| FFplay đóng khi đổi chất lượng | Sang generation mới, ứng dụng khởi động lại FFplay. Cửa sổ có thể đổi vị trí hoặc kích thước. Xem dòng `Buffering generation` và kiểm tra player mới. |
| Kết nối treo hoặc đứt | Sau timeout hoặc backlog kéo dài, phiên dừng. Chạy lại sender để có mã mới rồi join lại. |
| Muốn lặp test với bitrate cố định | Thêm `--fixed` cho sender. Dùng cùng relay và cùng cách giới hạn băng thông như lượt adaptive. |

Cấu hình tối thiểu có thể dùng `$env:CROC_RELAY = '192.168.1.20:9009'` và bỏ `--relay`. Sender `--screen 1` chọn màn hình chính. Receiver ưu tiên lời nhắc ẩn khi dùng trực tiếp. Trong kiểm thử tự động, có thể truyền mã qua stdin hoặc đặt `CROC_STREAM_CODE` trong môi trường tạm của tiến trình nhận. Chia sẻ mã qua kênh riêng và tránh lưu vào command history.
