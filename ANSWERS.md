# پاسخ‌ها

نام و شماره‌ی دانشجویی:
- محمدپارسا اسماعیلی - 40331002
- ابوالفضل تاجیک - 40331013
- علی جوهری طهرانی - 40331017

لینک Fork: <لینک Fork>
https://github.com/MParsa-ES/s09-labshop-resilience
خروجی آخرین `bash chaos.sh` (یا لینک اجرای Actions):

```text
================ LabShop chaos results ================
PASS  RES-1  PayFast hung for 8s, the shop answered in 2.9s
PASS  RES-2  declined: 1 call; 503 x2: paid on attempt 3; waits [192 82 94] ms; 503 forever: 3 attempts in 0.8s
PASS  RES-3  3 attempts, one charge: every attempt carried the same Idempotency-Key
PASS  RES-4  timeout: 504 + PAYMENT_UNKNOWN, then PAID by the reconciler; 503 x3: 503 + FAILED
PASS  RES-5  same key: same answer, one charge; other body: 409; five at once: one charge (answers: 409 409 409 409 201)
PASS  RES-6  3 orders paid while RabbitMQ was down; the kitchen got all 3 after it came back
PASS  RES-7  one event delivered twice: one ticket; messages are acked by the kitchen
PASS  RES-8  (optional) order 3 failed fast (0.0s, 503); orders were paid again after PayFast recovered
=======================================================
7 of 7 required problems pass
```

## علت ریشه‌ای و اصلاح (هر کدوم یکی دو خط)

| مشکل | علت ریشه‌ای | چی رو عوض کردید |
|---|---|---|
| RES-1 | `http.Client` در `shop/payfast.go` هیچ Timeout نداشت و در صورت کندی PayFast، اتصال و goroutine تا مدت طولانی بلاک می‌شد. | مقدار `PAYFAST_TIMEOUT_MS` از متغیر محیطی در `shop/main.go` خوانده شد و به `Timeout` کلاینت و `Dialer` در `NewPayFast` اعمال شد. |
| RES-2 | درخواست‌های غیرقابل‌تکرار (مثل `402`) هم Retry می‌شدند و فاصله‌ی بین تلاش‌ها ثابت (بدون Jitter) بود. | Retry محدود به خطای شبکه و کدهای `429/502/503/504` (حداکثر ۳ تلاش) شد و Exponential Backoff با Full Jitter اضافه شد. |
| RES-3 | در هر تلاش Retry یک `Idempotency-Key` جدید تولید می‌شد، در نتیجه PayFast هر تلاش را یک شارژ مستقل حساب می‌کرد. | تولید `key := newID()` به بیرون از حلقه‌ی Retry منتقل شد تا تمام تلاش‌های یک سفارش کلید یکسان بفرستند. |
| RES-4 | در زمان Timeout، سفارش به اشتباه `FAILED` و پاسخ `502` برگردانده می‌شد در حالی که ممکن بود PayFast کارت را شارژ کرده باشد. | در `outcome` برای حالت `Unknown` وضعیت `PAYMENT_UNKNOWN` و کد `504 UPSTREAM_TIMEOUT` (برای بررسی توسط Reconciler) و برای `Unavailable` وضعیت `FAILED` و کد `503 SERVICE_UNAVAILABLE` برگردانده شد. |
| RES-5 | بررسی وجود کلید قبل از شارژ و ذخیره‌ی آن بعد از شارژ باعث Race Condition در درخواست‌های هم‌زمان می‌شد و مغایرت بدنه‌ی درخواست هم بررسی نمی‌شد. | ثبت کلید با `INSERT ... ON CONFLICT DO NOTHING` در تراکنش اول همراه با ساخت سفارش انجام شد، شارژ بیرون تراکنش ماند، و ذخیره نهایی در تراکنش دوم انجام شد؛ در صورت تداخل بدنه `409 IDEMPOTENCY_KEY_REUSED` و در حال اجرا بودن `409 REQUEST_IN_PROGRESS` برگردانده می‌شود. |
| RES-6 | ذخیره وضعیت `PAID` در دیتابیس و ارسال مستقیم به RabbitMQ یک Dual Write بود و در زمان قطعی RabbitMQ رویدادها برای همیشه گم می‌شدند. | در `setStatus` به جای `Publish` مستقیم، رویداد با `insertEvent` داخل همان تراکنش دیتابیس در جدول `outbox` نوشته شد تا Relay آن را ارسال کند. |
| RES-7 | آشپزخانه بدون ذخیره شناسه رویدادها تیکت می‌ساخت (دوباره‌کاری روی پیام تکراری) و با `autoAck=true` پیام را پیش از Commit تایید می‌کرد. | `autoAck` به `false` تغییر کرد و در `handle` داخل یک تراکنش ابتدا `event_id` در `processed_events` درج می‌شود و فقط در صورت جدید بودن، تیکت ساخته و پس از Commit پیام `Ack` می‌شود. |
| RES-8 (اختیاری) | در زمان کندی مداوم PayFast، همه سفارش‌های جدید هم تا پایان Timeoutها معطل می‌ماندند. | یک Circuit Breaker در `PayFast.Charge` اضافه شد که

## پنج سؤال کوتاه

1. بعد از درست کردن RES-1، `chaos.sh` نشون داد یه سفارش سه بار شارژ شده. چرا درست کردن Timeout اوضاع رو بدتر کرد؟
چون بدون Timeout درخواست اول بعد از ۸ ثانیه همان جواب اول را می‌گرفت و دیگر تلاشی تکرار نمی‌شد؛ اما بعد از افزودن Timeout، `shop` جواب دیررس را خطا تشخیص داد و ۲ بار دیگر Retry کرد و چون در هر تلاش `Idempotency-Key` جدید می‌ساخت، PayFast هر ۳ تلاش را به‌عنوان شارژ جداگانه ثبت کرد.

2. چرا `504` با `PAYMENT_UNKNOWN` از `502 لطفاً دوباره تلاش کنید` درست‌تره؟ مشتری با جواب دوم چی کار می‌کنه؟
در Timeout نمی‌دانیم PayFast تراکنش را انجام داده یا نه؛ وقتی به مشتری می‌گوییم «شکست خورد، دوباره تلاش کنید»، مشتری دوباره سفارش ثبت می‌کند و دو بار از کارتش پول کسر می‌شود. اما `504` و وضعیت `PAYMENT_UNKNOWN` صادقانه ابهام را اعلام می‌کند تا Reconciler بعداً از PayFast استعلام بگیرد و نتیجه قطعی (`PAID` یا `FAILED`) را مشخص کند.

3. در RES-5، چرا «اول کلید رو پیدا کن، آخر کار ذخیره‌ش کن» با پنج درخواست هم‌زمان خراب می‌شه، ولی `INSERT ... ON CONFLICT` نه؟
در روش اول (Look-then-save)، هر ۵ درخواست هم‌زمان `SELECT` می‌زنند، هیچ ردیفی نمی‌بینند و هر ۵ تا وارد مرحله شارژ می‌شوند (Race Condition). اما در `INSERT ... ON CONFLICT DO NOTHING` روی کلید اصلی، دیتابیس به‌صورت اتمیک فقط به یک درخواست اجازه درج می‌دهد و بقیه را قفل و پس از Commit رد می‌کند.

4. با Outbox، آشپزخونه کِی ممکنه یه `OrderPaid` رو دو بار بگیره؟ چرا بعد از RES-7 این مشکلی نیست؟
اگر Relay پیام را با موفقیت به RabbitMQ بفرستد اما قبل از اجرای `UPDATE outbox SET published_at = now()` و Commit کرش کند (یا شبکه قطع شود)، در دور بعدی همان ردیف را دوباره منتشر می‌کند (تحویل حداقل یک‌بار). بعد از RES-7 چون آشپزخانه `event_id` را در `processed_events` در همان تراکنش ساخت تیکت ثبت می‌کند، دریافت مجدد همان `event_id` نادیده گرفته می‌شود و تیکت دوم ساخته نمی‌شود.

5. در سرویس تیم خودتون، یه فراخوانی بیرونی رو اسم ببرید که دقیقاً مشکل RES-4 رو داره (Timeout یعنی «نمی‌دونم»). اونجا وضعیت میانی چیه و کی اون رو حل می‌کنه؟
در سرویس بررسی تقلب (Fraud Detection)، زمانی که سرویس برای استعلام یا ثبت نتیجه ارزیابی ریسک/مسدودسازی تراکنش، سرویس پرداخت یا درگاه بیرونی (یا سرویس سفارش) را فراخوانی می‌کند و Timeout می‌خورد، نمی‌دانیم طرف مقابل درخواست را اعمال کرده یا نه. وضعیت میانی در اینجا `EVALUATION_UNKNOWN` (یا `PENDING_RECONCILIATION`) است و یک Job پس‌زمینه (Reconciler) به‌صورت دوره‌ای وضعیت نهایی تراکنش را از سرویس مقصد استعلام می‌گیرد و وضعیت را قطعی (`APPROVED` یا `REJECTED`) می‌کند.