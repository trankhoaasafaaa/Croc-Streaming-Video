# Kết quả kiểm thử Croc Live Screen

Ngày chạy 20/12/2026. Nguồn gốc fork `61dc1d3282cfbcb4d48ade38cf9982faa7b99d1d`. Nhánh `feat/live-screen-streaming`. Đối chứng upstream Croc v11.6.6 `440ed73844fd02a8185e6e6d2d4cd772388587dc`. Lab Debian 13 x86_64, Go 1.27.3, FFmpeg/FFplay 7.1.6 với libx264. Bài soak video đã bắt đầu trên cùng đường media trước khi bổ sung timeout backlog kéo dài. Bài codec và A/B ngắn đã chạy lại với logic cuối. Bài media dùng nguồn FFmpeg nhân tạo và FFplay SDL dummy, chạy qua TCP relay Croc thật trên loopback. Bộ giới hạn tốc độ đặt giữa relay và receiver. Các file log trong `verification/` của ZIP ghi thông số và kết quả từng lượt.

## Kiểm thử thực hiện

| Kiểm thử | Kết quả |
| --- | --- |
| Secure transport | 600,05 giây bản tin liên tục, hai chiều, cùng một phiên PAKE và relay. Không có manifest hay MP4 trung gian. |
| Fixed 720p/15 FPS và shutdown | FFplay đã giải mã trong khi FFmpeg vẫn chạy. Hủy sender làm receiver nhận STREAM_STOP và thu hồi tiến trình. Bài fixed thấy năm frame đầu sau khoảng 0,70 giây tính từ lúc bắt đầu bài thử. |
| Soak H.264 | 600,04 giây liên tục ở 720p/15 FPS qua relay, ít nhất 8.800 frame được FFplay giải mã. Thấy năm frame đầu sau 0,708 giây. |
| Adaptive 5 → 1 → 5 Mb/s | Giữ phiên Croc, điều chỉnh bitrate, FPS và độ phân giải. Một lượt có các target theo thứ tự 1.200 kbps/720p → 723 kbps/720p → 500 kbps/480p → 720 kbps/720p. Lượt khác đi thẳng P2→P1 khi EWMA thấp hơn. FFplay giải mã lại 720p sau phục hồi. Đỉnh relative lag ghi nhận 1.519 ms trong lượt adaptive và hàng đợi lấy mẫu mỗi đầu tối đa 1 AU. |
| Fixed trên cùng bộ giới hạn | Giữ P2 ở 1 Mb/s trong 15 giây. Relative lag quan sát cuối lượt là 3.341 ms, so với khoảng 0–4 ms trong đoạn 480p đã ổn định ở lượt adaptive. Đây là độ trễ tăng thêm theo mốc từng generation. |
| IDR và đổi codec | FFplay giải mã 1080p → 720p → 480p → 720p ở các generation thật. Generation 720p thiếu cấu hình được từ chối và dẫn đến REQUEST_IDR, sau đó decoder mở lại. |
| Bảo mật và biên protocol | Sai passphrase giữa hai peer, sai mode, sai version/session/channel, độ dài hỏng hoặc vượt giới hạn, thay đổi ciphertext, record trùng, TCP disconnect. Các bài đều đạt. |
| Go race detector và vet | Đạt trên các package stream, framing và PAKE. Bài FFmpeg qua Croc cũng đạt race detector. |
| CLI truyền tệp | Hai CLI truyền tệp 1 MiB qua Croc relay và đối chiếu byte/SHA-256. Lượt mixed với receiver upstream v11.6.6 cũng đạt. |
| Adaptive MP4 legacy | Ba lượt 25 / 5 / 1,2 Mb/s lần lượt chọn 1080p / 360p / 144p, đều khớp SHA-256. Các case integration với upstream đạt 12/12, gồm mixed, từ chối peer cũ, timeout, mất kết nối và hủy. |
| Windows x64 build | Cross-compile PE x86-64 của một CLI dùng cho cả sender và receiver. Khởi chạy native, gdigrab và cửa sổ FFplay Windows cần xác nhận trên máy thật. |

File video demo legacy được nhận sau khoảng 4,43 s, 6,10 s và 6,74 s lần lượt ở 25, 5 và 1,2 Mb/s. Đây là thời gian transfer theo script legacy, độc lập với độ trễ live video. Trong lượt adaptive của streaming, goodput 480p ổn định khoảng 430–570 kbps và khoảng 10 FPS tại đầu vào FFplay. Bài fixed-shaped đo toàn bộ cây tiến trình lab trong 16,69 giây, gồm 4,03 giây CPU user, 1,32 giây CPU system và đỉnh RSS của child lớn nhất 164.476 KiB. Số đo này gồm hoạt động của test runner và media subprocess, nên không dùng để báo mức RAM/CPU của binary Windows.

### Suite toàn repo

Chạy `go test ./...` trước và sau thay đổi. Khi bỏ proxy HTTP của môi trường để bài Store loopback kết nối trực tiếp, bản gốc và bản sau chỉnh sửa cùng còn bốn test fail:

- `internal/tailcat TestHalfClose`, `TestTailcat`: môi trường từ chối netlink của Tailscale.
- `src/install TestLinux32BitTargetsRemainInInstallerAndReleaseBuilds`: fork thiếu `.github/workflows/ci.yml` mà bài test đọc.
- `src/utils TestLocalIP`: môi trường lab không trả một địa chỉ non-loopback mà assertion chấp nhận.

Giữ nguyên các test này. Lần chạy với proxy mặc định còn gặp `TestStoreCommandUploads`. Với proxy HTTP/HTTPS/ALL bỏ khỏi môi trường test, bài Store đạt ở cả hai checkout.

## Lệnh chạy lại

Chạy từ thư mục source, với Go 1.27.3 trong PATH. Bài media cần FFmpeg và FFplay trên Linux. Không đặt biến môi trường soak cho test chạy ngắn.

```bash
env -u HTTP_PROXY -u HTTPS_PROXY -u ALL_PROXY go test -count=1 ./...
go test -race -count=1 ./src/screenshare ./src/comm ./src/codephrase ./src/pakekey
go vet ./src/screenshare ./src/comm ./src/pakekey ./src/codephrase ./src/cli
CROC_SCREEN_SOAK=1 go test -v -count=1 -timeout 11m ./src/screenshare -run '^TestContinuousCrocTransport$'
CROC_SCREEN_MEDIA_TEST=soak go test -v -count=1 -timeout 12m ./src/screenshare -run '^TestFFmpegOverCroc$'
CROC_SCREEN_MEDIA_TEST=fixed go test -v -count=1 ./src/screenshare -run '^TestFFmpegOverCroc$'
CROC_SCREEN_MEDIA_TEST=fixed-shaped go test -v -count=1 ./src/screenshare -run '^TestFFmpegOverCroc$'
CROC_SCREEN_MEDIA_TEST=shaped CROC_SCREEN_CODEC_TEST=1 go test -race -v -count=1 -timeout 110s ./src/screenshare
GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -o croc-adaptive.exe .
bash scripts/adaptive-video/run-demo.sh
```

Đối chứng đầy đủ với v11.6.6 sau khi có fixtures từ demo:

```bash
git clone --depth 1 --branch v11.6.6 https://github.com/schollz/croc.git ../croc-upstream
(cd ../croc-upstream && go build -o ../croc-upstream-bin .)
go build -o ../croc-adaptive .
fixtures=$(find .croc-demo -type d -name fixtures | sort | tail -1)
python3 scripts/adaptive-video/demo.py --baseline ../croc-upstream-bin --adaptive ../croc-adaptive \
  --fixtures "$fixtures" --output legacy-integration.csv --suite integration --workers 2 --timeout 35
```

## Trạng thái nghiệm thu

| Tiêu chí | Trạng thái |
| --- | --- |
| AC-01, AC-02 | Build Windows x64 đạt; cùng một PE cho hai vai trò |
| AC-03 | Phụ thuộc có preflight và lỗi rõ; CLI Linux kiểm tra được báo thiếu FFplay; kiểm tra FFmpeg/gdigrab native còn mở |
| AC-04, AC-07, AC-08 | Cần chạy desktop và playback window trên hai máy Windows |
| AC-05, AC-06, AC-09 | Có bằng chứng encode, decode và vận chuyển qua relay Croc trong lab Linux; soak Windows còn mở |
| AC-10 đến AC-15 | Đạt kiểm thử lab về feedback, adaptation, generation, giới hạn queue và clean stop; cần xác nhận trải nghiệm trên Windows |
| AC-16 | Relay cục bộ đã chạy trên loopback. LAN giữa hai máy Windows còn mở. |
| AC-17 | Internet qua relay riêng hoặc public còn mở. Workspace không phân giải trực tiếp các endpoint relay công cộng khi thử TCP 9009. |
| AC-18 đến AC-20 | Đạt các bài truyền tệp, adaptive MP4 và kiểm tra bảo mật đã liệt kê |

## Xác nhận trên hai máy Windows

1. Làm theo [hướng dẫn setup](SCREEN_WINDOWS_SETUP.md). Trên A mở editor, gõ chữ, cuộn trang và đổi cửa sổ. Trên B xác nhận nội dung thay đổi trong khi A vẫn chia sẻ. Giữ phiên ít nhất 10 phút. Thử Ctrl+C và đóng FFplay ở hai lượt riêng. Kiểm tra Task Manager đã thu hồi tiến trình media.
2. Thực hiện trên LAN và lặp lại với A trên Wi-Fi, B trên hotspot, hai đầu vào cùng relay Internet. Ghi mạng, RTT, loss, goodput, thời điểm mở player và các dòng generation. Điều kiện đối chiếu Internet là goodput ít nhất 5 Mb/s, RTT tối đa 150 ms và loss tối đa 1%. Nếu có thiết bị giới hạn băng thông, chạy 5 → 1 → 5 Mb/s cho cả fixed và adaptive.
3. Đo glass-to-glass bằng một máy quay nhìn thấy hai màn hình trong cùng khung. Dùng đồng hồ đếm có mili giây trên desktop A hoặc chuyển màu rõ ràng. Với đồng hồ, tại mỗi frame camera đọc số trên A và số được hiển thị qua FFplay trên B. Với đổi màu, lấy số frame camera giữa hai lần đổi, chia cho FPS camera. Lấy ít nhất 30 mẫu cho mỗi điều kiện, ghi P50 và P95. Tính P95 bằng phần tử thứ `ceil(0,95 × n)` trong danh sách đã sắp xếp, đánh số từ 1. Mục tiêu P95 ≤ 5 giây. Hiện chưa có số đo glass-to-glass trên Windows.
4. Dùng Task Manager hoặc `Get-Process croc-adaptive, ffmpeg, ffplay -ErrorAction SilentlyContinue | Select-Object Id,ProcessName,CPU,WorkingSet64,PeakWorkingSet64`. Lấy mẫu cả hai máy mỗi giây trong ba khoảng 5 → 1 → 5 Mb/s và xem log queue tuổi, bitrate, goodput, FPS cấp player. Dùng video camera hoặc công cụ đo display nếu cần FPS thực sự hiển thị.
