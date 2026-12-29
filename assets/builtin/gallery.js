// Each top-level figure is a lightbox group, styled by $gallery.css.
// Without JavaScript, figure links open the original images.
document.addEventListener('DOMContentLoaded', () => {
    const groups = [...document.querySelectorAll('figure')]
        .filter((figure) => !figure.parentElement.closest('figure'));
    const galleries = groups.filter((figure) => figure.classList.contains('gallery'));

    function tiles(group) {
        const boxes = group.classList.contains('gallery') ? [...group.querySelectorAll(':scope > figure')] : [group];
        return boxes
            .map((box) => ({
                box,
                link: box.querySelector(':scope > a'),
                caption: box.querySelector(':scope > figcaption'),
            }))
            .filter((tile) => tile.link);
    }

    // The CSS phantom absorbs final-row space with a 25% fallback. Size it so
    // those tiles match the preceding row. Re-running is safe because the
    // phantom cannot change tile breaks or the preceding row's height.
    function sizeLastRow(gallery) {
        const reset = () => {
            gallery.style.removeProperty('--phantom-basis');
            gallery.style.removeProperty('--phantom-grow');
        };
        const rows = new Map();
        for (const { box } of tiles(gallery)) {
            const top = box.offsetTop;
            if (!rows.has(top)) rows.set(top, []);
            rows.get(top).push(box);
        }
        // Let CSS handle one-row or hidden galleries.
        if (rows.size < 2) return reset();
        const tops = [...rows.keys()].sort((a, b) => a - b);
        const lastRow = rows.get(tops[tops.length - 1]);
        const height = rows.get(tops[tops.length - 2])[0].getBoundingClientRect().height;
        let sumRatios = 0;
        for (const box of lastRow) {
            const ratio = parseFloat(box.style.getPropertyValue('--aspect-ratio'));
            if (!ratio) return reset(); // keep CSS fallback for unknown ratios
            sumRatios += ratio;
        }
        // The phantom needs its own leading gap, even with a zero basis.
        const gap = parseFloat(getComputedStyle(gallery).columnGap) || 0;
        const basis = gallery.clientWidth - sumRatios * height - gap * lastRow.length;
        gallery.style.setProperty('--phantom-basis', Math.max(basis, 0) + 'px');
        gallery.style.setProperty('--phantom-grow', '0');
    }

    galleries.forEach(sizeLastRow);

    // Numbering across the page keeps names from different groups distinct.
    // /foo/ and /foo/index.html both name downloads foo.
    const segment = location.pathname.replace(/(^|\/)index\.html$/, '').split('/').filter(Boolean).pop() ?? '';
    let pageName = segment.replace(/\.html$/, '');
    try { pageName = decodeURIComponent(pageName); } catch { /* keep a malformed escape as written */ }
    // Keep a secret page's token out of file names, which may be shared.
    pageName = pageName.replace(/~[a-z2-7]{24}$/, '').trim() || location.hostname || document.title.trim();
    const downloadNames = new Map();
    groups.flatMap(tiles).forEach(({ link }, i) => {
        const ext = link.pathname.match(/\.[^./]*$/)?.[0] ?? '';
        downloadNames.set(link, `${pageName} ${String(i + 1).padStart(3, '0')}${ext}`);
    });

    // Images on another origin need an Access-Control-Allow-Origin header.
    async function fetchBlob(url) {
        const response = await fetch(url);
        if (!response.ok) throw new Error(`${url}: ${response.status}`);
        return response.blob();
    }

    function save(blob, name) {
        const a = document.createElement('a');
        a.href = URL.createObjectURL(blob);
        a.download = name;
        document.body.appendChild(a);
        a.click();
        a.remove();
        // Revoking at once can cancel the download.
        setTimeout(() => URL.revokeObjectURL(a.href), 60000);
    }

    const lightboxResizers = [];
    let relayout = false;
    window.addEventListener('resize', () => {
        if (relayout) return;
        relayout = true;
        requestAnimationFrame(() => {
            relayout = false;
            galleries.forEach(sizeLastRow);
            lightboxResizers.forEach((resize) => resize());
        });
    });

    groups.forEach((gallery) => {
        let openLightbox;
        gallery.addEventListener('click', (event) => {
            // Preserve browser actions for modified clicks.
            if (event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return;
            const link = event.target.closest('a');
            const group = tiles(gallery);
            const index = group.findIndex((tile) => tile.link === link);
            if (index < 0) return;
            const images = group.map((tile) => tile.link.querySelector('img'));
            if (!images.every((image) => image && image.src)) return;
            event.preventDefault();
            // A tile's caption element wins over its image's title and alt.
            const captions = group.map((tile, i) =>
                (tile.caption ? tile.caption.textContent : images[i].title || images[i].alt).trim());
            openLightbox ??= buildLightbox(images, captions, group.map((tile) => tile.link));
            openLightbox(index);
        });
    });

    function refreshImages(lightbox) {
        // Safari may retain a smaller srcset candidate after a viewport resize.
        lightbox.querySelectorAll('img[srcset]').forEach((image) => {
            image.sizes = '101vw';
            image.sizes = '100vw';
        });
    }

    function createButton(parent, cls, text, label) {
        const button = document.createElement('button');
        button.type = 'button';
        button.className = cls;
        button.textContent = text;
        button.setAttribute('aria-label', label);
        parent.appendChild(button);
        return button;
    }

    // The tile links open the full-size images, which the download link saves.
    function buildLightbox(images, captions, links) {
        const lightbox = document.createElement('dialog');
        lightbox.className = 'lightbox';
        lightbox.setAttribute('aria-label', 'Image gallery');
        document.body.appendChild(lightbox);

        const prevBtn = createButton(lightbox, 'lightbox-prev', '❮', 'Previous image');
        const nextBtn = createButton(lightbox, 'lightbox-next', '❯', 'Next image');
        prevBtn.hidden = nextBtn.hidden = images.length < 2;
        const closeBtn = createButton(lightbox, 'lightbox-close', '×', 'Close gallery');
        closeBtn.autofocus = true;

        const downloadLink = document.createElement('a');
        downloadLink.className = 'lightbox-download';
        downloadLink.setAttribute('aria-label', 'Download image');
        downloadLink.innerHTML = '<svg viewBox="0 0 24 24" width="22" height="22" fill="none" stroke="currentColor" ' +
            'stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">' +
            '<path d="M12 4v11M7 10l5 5 5-5M5 20h14"/></svg>';
        lightbox.appendChild(downloadLink);
        // Browsers ignore the download attribute of a link to another origin
        // and open the image, so fetch those images to save them.
        downloadLink.addEventListener('click', async (event) => {
            if (downloadLink.origin === location.origin) return;
            if (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return;
            event.preventDefault();
            if (downloadLink.ariaBusy === 'true') return;
            const { href, download } = downloadLink;
            downloadLink.ariaBusy = 'true';
            try {
                save(await fetchBlob(href), download);
            } catch (err) {
                console.error(err);
                location.href = href;
            } finally {
                downloadLink.ariaBusy = 'false';
            }
        });

        const scroller = document.createElement('div');
        scroller.className = 'lightbox-scroller';
        lightbox.appendChild(scroller);

        images.forEach((image, i) => {
            const slide = document.createElement('figure');
            slide.className = 'lightbox-slide';
            scroller.appendChild(slide);

            const lbImage = document.createElement('img');
            lbImage.alt = image.alt;
            lbImage.loading = 'lazy';
            lbImage.sizes = '100vw';
            if (image.srcset) lbImage.srcset = image.srcset;
            lbImage.src = image.src;
            slide.appendChild(lbImage);

            const text = captions[i];
            if (text) {
                const caption = document.createElement('figcaption');
                caption.className = 'lightbox-caption';
                caption.textContent = text;
                slide.appendChild(caption);
            }
        });

        let currentIndex = 0;
        function setIndex(index) {
            currentIndex = Math.min(Math.max(index, 0), images.length - 1);
            prevBtn.disabled = currentIndex === 0;
            nextBtn.disabled = currentIndex === images.length - 1;
            downloadLink.href = links[currentIndex].href;
            downloadLink.download = downloadNames.get(links[currentIndex]);
        }

        function goTo(index, behavior = 'auto') {
            resetZoom();
            setIndex(index);
            scroller.scrollTo({ left: scroller.clientWidth * currentIndex, behavior });
        }

        function settle() {
            if (lightbox.open && scroller.clientWidth) {
                setIndex(Math.round(scroller.scrollLeft / scroller.clientWidth));
            }
        }
        // Older Safari lacks scrollend; treat a pause in scrolling as its end.
        if ('onscrollend' in scroller) {
            scroller.addEventListener('scrollend', settle);
        } else {
            let scrollTimer;
            scroller.addEventListener('scroll', () => {
                clearTimeout(scrollTimer);
                scrollTimer = setTimeout(settle, 150);
            });
        }
        prevBtn.addEventListener('click', () => goTo(currentIndex - 1));
        nextBtn.addEventListener('click', () => goTo(currentIndex + 1));
        closeBtn.addEventListener('click', () => lightbox.close());

        // The current image is scaled about its center, which is also the
        // slide's center, then moved by x and y. Scale 1 fits the screen.
        const lbImages = [...scroller.querySelectorAll('img')];
        let scale = 1;
        let x = 0;
        let y = 0;
        let sizesTimer;

        function applyZoom(animate) {
            const image = lbImages[currentIndex];
            const maxX = Math.max(0, (image.offsetWidth * scale - scroller.clientWidth) / 2);
            const maxY = Math.max(0, (image.offsetHeight * scale - scroller.clientHeight) / 2);
            x = Math.min(Math.max(x, -maxX), maxX);
            y = Math.min(Math.max(y, -maxY), maxY);
            image.style.transition = animate ? '' : 'none';
            image.style.transform = scale > 1 ? `translate(${x}px, ${y}px) scale(${scale})` : '';
            lightbox.classList.toggle('lightbox-zoomed', scale > 1);
        }

        function resetZoom() {
            clearTimeout(sizesTimer);
            scale = 1;
            applyZoom(false);
        }

        // The scale that shows one image pixel per device pixel, but at least 2.
        function detailScale() {
            const image = lbImages[currentIndex];
            // With a srcset, naturalWidth depends on sizes, not on the file.
            const width = Number(images[currentIndex].getAttribute('width')) || (image.srcset ? 0 : image.naturalWidth);
            return Math.max(2, width / (image.offsetWidth * devicePixelRatio));
        }

        // Zoom while keeping the point at clientX, clientY in place.
        function zoomTo(newScale, clientX, clientY, animate = false) {
            const image = lbImages[currentIndex];
            if (!image.naturalWidth || !image.offsetWidth) return; // not loaded
            newScale = Math.min(Math.max(newScale, 1), detailScale() * 2);
            if (scale === 1 && newScale > 1) {
                // Finish any slide change before covering the screen.
                scroller.scrollTo({ left: scroller.clientWidth * currentIndex, behavior: 'instant' });
            }
            const pointX = clientX - scroller.clientWidth / 2;
            const pointY = clientY - scroller.clientHeight / 2;
            x = pointX - (pointX - x) * newScale / scale;
            y = pointY - (pointY - y) * newScale / scale;
            scale = newScale;
            applyZoom(animate);
            // Load a sharper srcset candidate once the scale settles.
            clearTimeout(sizesTimer);
            if (!image.srcset || scale === 1) return;
            sizesTimer = setTimeout(() => {
                const width = Math.ceil(Math.max(image.offsetWidth * scale, scroller.clientWidth));
                // Keep a larger candidate that is already loaded.
                if (!image.sizes.endsWith('px') || width > parseFloat(image.sizes)) image.sizes = `${width}px`;
            }, 200);
        }

        function zoomAtCenter(newScale) {
            zoomTo(newScale, scroller.clientWidth / 2, scroller.clientHeight / 2, true);
        }

        function toggleZoom(event) {
            zoomTo(scale > 1 ? 1 : detailScale(), event.clientX, event.clientY, true);
        }

        function pan(dx, dy, animate = false) {
            x += dx;
            y += dy;
            applyZoom(animate);
        }

        // A mouse click or a double tap toggles zoom.
        let pointerType = 'mouse';
        let dragged = false;
        let lastTap;
        scroller.addEventListener('pointerdown', (event) => {
            pointerType = event.pointerType;
            dragged = false;
        });
        scroller.addEventListener('click', (event) => {
            if (dragged) return;
            // Skip the second click of a double-click, which would undo the
            // first or act on the lightbox that it just opened.
            if (pointerType === 'mouse' && event.detail > 1) return;
            if (event.target.tagName !== 'IMG') {
                lightbox.close();
            } else if (pointerType === 'mouse') {
                toggleZoom(event);
            } else if (lastTap && event.timeStamp - lastTap.timeStamp < 350 &&
                Math.hypot(event.clientX - lastTap.clientX, event.clientY - lastTap.clientY) < 40) {
                lastTap = undefined;
                toggleZoom(event);
            } else {
                lastTap = event;
            }
        });

        let drag;
        scroller.addEventListener('mousedown', (event) => {
            if (scale === 1 || event.button !== 0) return;
            event.preventDefault(); // no native image drag
            drag = { x: event.clientX, y: event.clientY };
        });
        lightbox.addEventListener('mousemove', (event) => {
            if (!drag) return;
            // The button may have been released outside the window.
            if (scale === 1 || !(event.buttons & 1)) {
                drag = undefined;
                return;
            }
            const dx = event.clientX - drag.x;
            const dy = event.clientY - drag.y;
            if (!dragged && Math.hypot(dx, dy) < 4) return;
            dragged = true;
            drag = { x: event.clientX, y: event.clientY };
            pan(dx, dy);
        });
        lightbox.addEventListener('mouseup', () => { drag = undefined; });

        // Touch events, unlike pointer events, can stop the scroller from
        // taking over a gesture. One finger swipes slides until zoomed.
        let touch;
        function readTouches(touches) {
            const [a, b = a] = touches;
            return {
                count: Math.min(touches.length, 2),
                x: (a.clientX + b.clientX) / 2,
                y: (a.clientY + b.clientY) / 2,
                distance: Math.hypot(a.clientX - b.clientX, a.clientY - b.clientY),
            };
        }
        function startTouch(event) {
            touch = event.touches.length > 0 ? readTouches(event.touches) : undefined;
            if (event.touches.length > 1 && event.cancelable) event.preventDefault();
        }
        scroller.addEventListener('touchstart', startTouch, { passive: false });
        scroller.addEventListener('touchend', startTouch);
        scroller.addEventListener('touchcancel', startTouch);
        scroller.addEventListener('touchmove', (event) => {
            // An uncancelable move belongs to a scroll in progress.
            if (!touch || !event.cancelable || (scale === 1 && event.touches.length < 2)) return;
            event.preventDefault();
            const next = readTouches(event.touches);
            if (next.count === touch.count) {
                if (scale > 1) pan(next.x - touch.x, next.y - touch.y);
                if (next.count === 2 && touch.distance > 0) {
                    zoomTo(scale * next.distance / touch.distance, next.x, next.y);
                }
            }
            touch = next;
        }, { passive: false });

        // Browsers report a trackpad pinch as a wheel event with ctrlKey set,
        // except Safari, which sends gesture events.
        scroller.addEventListener('wheel', (event) => {
            if (!event.ctrlKey && scale === 1) return;
            event.preventDefault();
            const unit = event.deltaMode === WheelEvent.DOM_DELTA_LINE ? 16 : 1;
            if (event.ctrlKey) {
                const delta = Math.min(Math.max(event.deltaY * unit, -30), 30);
                zoomTo(scale * Math.exp(-delta / 100), event.clientX, event.clientY);
            } else {
                pan(-event.deltaX * unit, -event.deltaY * unit);
            }
        }, { passive: false });
        let gestureScale = 1;
        scroller.addEventListener('gesturestart', (event) => {
            event.preventDefault();
            gestureScale = event.scale;
        });
        scroller.addEventListener('gesturechange', (event) => {
            event.preventDefault();
            // Touch screens send these too, alongside touch events.
            if (pointerType !== 'mouse') return;
            zoomTo(scale * event.scale / gestureScale, event.clientX, event.clientY);
            gestureScale = event.scale;
        });

        let cursorTimer;
        lightbox.addEventListener('mousemove', () => {
            lightbox.classList.remove('lightbox-idle');
            clearTimeout(cursorTimer);
            cursorTimer = setTimeout(() => lightbox.classList.add('lightbox-idle'), 2000);
        });
        lightbox.addEventListener('close', () => {
            clearTimeout(cursorTimer);
            lightbox.classList.remove('lightbox-idle');
            drag = touch = lastTap = undefined;
            resetZoom();
        });
        // Listen on the document because disabling a focused button moves
        // focus out of the dialog.
        document.addEventListener('keydown', (event) => {
            if (!lightbox.open) return;
            const arrow = { ArrowLeft: [-1, 0], ArrowRight: [1, 0], ArrowUp: [0, -1], ArrowDown: [0, 1] }[event.key];
            if (arrow && scale > 1) {
                pan(-arrow[0] * scroller.clientWidth / 4, -arrow[1] * scroller.clientHeight / 4, true);
            } else if (arrow?.[0]) {
                goTo(currentIndex + arrow[0]);
            } else if (event.metaKey || event.ctrlKey || event.altKey) {
                return; // leave browser zoom alone
            } else if (event.key === '+' || event.key === '=') {
                zoomAtCenter(scale * 1.5);
            } else if (event.key === '-') {
                zoomAtCenter(scale / 1.5);
            } else if (event.key === '0') {
                zoomAtCenter(1);
            } else {
                return;
            }
            event.preventDefault();
        });

        // Scroll snap alone may not keep the slide, as when a phone rotates.
        // Keep zoom when only viewport height changes, such as a mobile URL bar.
        let lastWidth = 0;
        lightboxResizers.push(() => {
            if (!lightbox.open) return;
            if (scroller.clientWidth !== lastWidth) {
                lastWidth = scroller.clientWidth;
                refreshImages(lightbox);
                goTo(currentIndex, 'instant');
            } else if (scale > 1) {
                applyZoom(false);
            }
        });

        return (index) => {
            lightbox.showModal();
            lastWidth = scroller.clientWidth;
            goTo(index, 'instant');
            refreshImages(lightbox);
        };
    }
});
